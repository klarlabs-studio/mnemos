package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"go.klarlabs.de/mnemos"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/ports"
)

// handleClaim routes `mnemos claim <subcommand> ...`.
func handleClaim(args []string, f Flags) {
	if len(args) == 0 {
		exitWithMnemosError(false, NewUserError("claim requires a subcommand: record | salience"))
		return
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "record":
		if err := runClaimRecord(rest); err != nil {
			exitWithMnemosError(f.Verbose, err)
		}
	case "salience":
		handleClaimSalience(rest)
	default:
		exitWithMnemosError(false, NewUserError("unknown claim subcommand %q (want record | salience)", sub))
	}
}

// missingEvidenceError is what `claim record` reports for a claim that names no
// evidence event. The requirement stands — claims require evidence — but the
// refusal says which flag supplies it and offers the route that needs no event
// id at all. Before #604 the CLI printed only "error: record claim", with or
// without --verbose.
func missingEvidenceError() *MnemosError {
	return &MnemosError{
		Code: ExitUsage,
		Message: "claim record needs evidence: pass --event-ids <id>[,<id>...] naming the stored " +
			"event(s) the claim is drawn from (claims require evidence; a claim without any is rejected)",
		Hint: "To let Mnemos record the source and link it for you, run:\n" +
			"  mnemos process --text \"<the source text the claim comes from>\"\n" +
			"which stores the text as an event and extracts its claims with that event as evidence.",
	}
}

// runClaimRecord persists a pre-built claim via the public
// [mnemos.Memory.RememberClaim] API. This is the CLI counterpart of
// the library's Mode 3 input (agent-supplied claims); the MCP path
// is the `remember` tool.
func runClaimRecord(args []string) error {
	fs := flag.NewFlagSet("claim record", flag.ContinueOnError)
	var (
		text       = fs.String("text", "", "claim text (required)")
		claimType  = fs.String("type", "fact", "claim type: fact | hypothesis | decision | test_result")
		confidence = fs.Float64("confidence", 1.0, "agent confidence in [0, 1]")
		runID      = fs.String("run-id", "", "optional run id for scoped recall")
		eventIDs   = fs.String("event-ids", "", "comma-separated event ids to link as evidence")
		validFrom  = fs.String("valid-from", "", "RFC3339 timestamp when the claim first became true")
		validUntil = fs.String("valid-until", "", "RFC3339 timestamp when the claim stopped being true")
		global     = fs.Bool("global", false, "tag the claim to always float up to the central brain via `mnemos float-back`")
		salience   = fs.Float64("salience", -1, "explicit salience / stakes weight in [0,1] (ADR 0013 §4); omit for neutral")
	)
	if err := fs.Parse(args); err != nil {
		return NewUserError("%v", err)
	}
	if strings.TrimSpace(*text) == "" {
		return NewUserError("--text is required")
	}

	item := mnemos.ClaimItem{
		Text:       *text,
		Type:       *claimType,
		Confidence: *confidence,
		RunID:      *runID,
		Global:     *global,
	}
	// -1 is the "unset" sentinel; any value in [0,1] is an explicit override.
	if *salience >= 0 {
		if *salience > 1 {
			return NewUserError("--salience must be in [0, 1]")
		}
		item.Salience = *salience
		item.HasSalience = true
	}
	if *eventIDs != "" {
		for id := range strings.SplitSeq(*eventIDs, ",") {
			id = strings.TrimSpace(id)
			if id != "" {
				item.EventIDs = append(item.EventIDs, id)
			}
		}
	}
	if s := strings.TrimSpace(*validFrom); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return NewUserError("--valid-from must be RFC3339: %v", err)
		}
		item.ValidFrom = t
	}
	if s := strings.TrimSpace(*validUntil); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return NewUserError("--valid-until must be RFC3339: %v", err)
		}
		item.ValidUntil = t
	}

	// Refuse before opening the store: nothing below can succeed without
	// evidence, and the library would reject it only after a store was opened.
	if len(item.EventIDs) == 0 {
		return missingEvidenceError()
	}

	ctx := context.Background()
	actor := resolveCLIActor()

	mem, err := newLibraryMemory(ctx, actor)
	if err != nil {
		return NewSystemError(err, "open memory")
	}
	defer func() { _ = mem.Close() }()

	got, err := mem.RememberClaimDetailed(ctx, item)
	if errors.Is(err, mnemos.ErrClaimRequiresEvidence) {
		return missingEvidenceError()
	}
	if err != nil {
		return NewSystemError(err, "record claim")
	}
	if got.Known {
		fmt.Printf("claim already known as %s; evidence linked\n", got.ID)
		return nil
	}
	fmt.Printf("recorded claim %s\n", got.ID)
	return nil
}

// handleClaimSalience routes `mnemos claim salience set <claim-id> <0..1>` — the
// explicit-override path for the unified salience / stakes weight (ADR 0013 §4).
// It writes the reserved "salience" confidence component on an EXISTING claim,
// leaving the claim's trust score untouched (salience is inert to trust). Reuses
// the ports.BeliefCreditWriter component-writer capability — no schema change.
func handleClaimSalience(args []string) {
	if len(args) < 1 || args[0] != "set" {
		exitWithMnemosError(false, NewUserError("claim salience requires: set <claim-id> <0..1>"))
		return
	}
	rest := args[1:]
	if len(rest) != 2 {
		exitWithMnemosError(false, NewUserError("usage: claim salience set <claim-id> <0..1>"))
		return
	}
	claimID := strings.TrimSpace(rest[0])
	if claimID == "" {
		exitWithMnemosError(false, NewUserError("claim id is required"))
		return
	}
	val, err := strconv.ParseFloat(rest[1], 64)
	if err != nil || val < 0 || val > 1 {
		exitWithMnemosError(false, NewUserError("salience must be a float in [0, 1]"))
		return
	}

	ctx := context.Background()
	conn, err := openConn(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer func() { _ = conn.Close() }()

	writer, ok := conn.Claims.(ports.BeliefCreditWriter)
	if !ok {
		exitWithMnemosError(false, NewUserError("this store backend does not support setting confidence components"))
		return
	}
	claims, err := conn.Claims.ListByIDs(ctx, []string{claimID})
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "load claim %s", claimID))
		return
	}
	if len(claims) == 0 {
		exitWithMnemosError(false, NewUserError("no claim with id %q", claimID))
		return
	}
	c := claims[0]
	merged := make(map[string]float64, len(c.ConfidenceComponents)+1)
	for k, v := range c.ConfidenceComponents {
		merged[k] = v
	}
	merged[domain.SalienceComponentKey] = val
	if err := writer.ApplyBeliefCredit(ctx, claimID, merged, c.TrustScore); err != nil {
		exitWithMnemosError(false, NewSystemError(err, "set salience for %s", claimID))
		return
	}
	fmt.Printf("set salience=%.3f on claim %s\n", val, claimID)
}

// resolveCLIActor reads MNEMOS_USER_ID for attribution, falling back
// to a CLI-default if unset. Mirrors the MCP actor resolution but
// uses a CLI-specific sentinel so audit can distinguish the source.
func resolveCLIActor() string {
	if v := os.Getenv("MNEMOS_USER_ID"); v != "" {
		return v
	}
	return "<cli>"
}

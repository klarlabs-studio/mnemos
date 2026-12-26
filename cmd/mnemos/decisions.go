package main

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/attribution"
	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	"go.klarlabs.de/mnemos/internal/store"
)

// handleDecision routes `mnemos decision <subcommand> ...`.
func handleDecision(args []string, f Flags) {
	if len(args) == 0 {
		exitWithMnemosError(false, NewUserError("usage: mnemos decision <record|list|show|history|link|unlink|observe|attach-outcome|delete>"))
		return
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "record":
		handleDecisionRecord(cliWriter(f), rest)
	case "list":
		handleDecisionList(rest)
	case "show":
		handleDecisionShow(rest)
	case "history":
		handleDecisionHistory(rest)
	case "link", "unlink":
		handleDecisionLink(cliWriter(f), rest, sub == "unlink")
	case "observe":
		handleDecisionObserve(rest)
	case "attach-outcome":
		handleDecisionAttachOutcome(cliWriter(f), rest)
	case "delete":
		handleDecisionDelete(cliWriter(f), rest, f)
	default:
		exitWithMnemosError(false, NewUserError("unknown decision subcommand %q (want record, list, show, history, link, unlink, observe, attach-outcome, delete)", sub))
	}
}

// cliWriter returns a context that says who runs this command (ADR 0052).
func cliWriter(f Flags) context.Context {
	user := strings.TrimSpace(f.Actor)
	if user == "" {
		user = os.Getenv("MNEMOS_USER_ID")
	}
	return attribution.With(context.Background(), attribution.FromCLI(user, os.Getenv))
}

type decisionRecordArgs struct {
	id           string
	statement    string
	plan         string
	reasoning    string
	risk         string
	beliefs      []string
	alternatives []string
	chosenAt     time.Time
	outcomeID    string
	decidedBy    domain.DecidedBy
	scope        domain.Scope
	expectation  *decisionExpectationInput
	refs         []string
}

func parseDecisionRecordArgs(args []string) (decisionRecordArgs, error) {
	out := decisionRecordArgs{chosenAt: time.Now().UTC(), risk: string(domain.RiskLevelMedium)}
	var expect decisionExpectationInput
	var expects, details bool // --expect given; --tolerance or --horizon given
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--id":
			if i+1 >= len(args) {
				return out, errorf("--id requires a value")
			}
			out.id = args[i+1]
			i++
		case "--statement":
			if i+1 >= len(args) {
				return out, errorf("--statement requires a value")
			}
			out.statement = args[i+1]
			i++
		case "--plan":
			if i+1 >= len(args) {
				return out, errorf("--plan requires a value")
			}
			out.plan = args[i+1]
			i++
		case "--reasoning":
			if i+1 >= len(args) {
				return out, errorf("--reasoning requires a value")
			}
			out.reasoning = args[i+1]
			i++
		case "--risk":
			if i+1 >= len(args) {
				return out, errorf("--risk requires a value")
			}
			out.risk = args[i+1]
			i++
		case "--belief":
			if i+1 >= len(args) {
				return out, errorf("--belief requires a value")
			}
			out.beliefs = append(out.beliefs, args[i+1])
			i++
		case "--alternative":
			if i+1 >= len(args) {
				return out, errorf("--alternative requires a value")
			}
			out.alternatives = append(out.alternatives, args[i+1])
			i++
		case "--chosen-at":
			if i+1 >= len(args) {
				return out, errorf("--chosen-at requires a value")
			}
			t, err := parseTimeArg(args[i+1])
			if err != nil {
				return out, err
			}
			out.chosenAt = t
			i++
		case "--outcome":
			if i+1 >= len(args) {
				return out, errorf("--outcome requires a value")
			}
			out.outcomeID = args[i+1]
			i++
		case "--decided-by":
			if i+1 >= len(args) {
				return out, errorf("--decided-by requires a value")
			}
			by, err := domain.ParseDecidedBy(args[i+1])
			if err != nil {
				return out, errorf("--decided-by: %v", err)
			}
			out.decidedBy = by
			i++
		case "--ref":
			if i+1 >= len(args) {
				return out, errorf("--ref requires a value")
			}
			if _, err := domain.ParseReference(args[i+1]); err != nil {
				return out, errorf("--ref: %v", err)
			}
			out.refs = append(out.refs, args[i+1])
			i++
		case "--service", "--env", "--team":
			if i+1 >= len(args) {
				return out, errorf("%s requires a value", args[i])
			}
			switch args[i] {
			case "--service":
				out.scope.Service = args[i+1]
			case "--env":
				out.scope.Env = args[i+1]
			case "--team":
				out.scope.Team = args[i+1]
			}
			i++
		case "--expect", "--tolerance":
			if i+1 >= len(args) {
				return out, errorf("%s requires a value", args[i])
			}
			value, err := strconv.ParseFloat(args[i+1], 64)
			if err != nil {
				return out, errorf("%s %q is not a number", args[i], args[i+1])
			}
			if args[i] == "--expect" {
				expect.Predicted, expects = value, true
			} else {
				expect.Tolerance, details = value, true
			}
			i++
		case "--horizon":
			if i+1 >= len(args) {
				return out, errorf("--horizon requires a value")
			}
			expect.Horizon, details = args[i+1], true
			i++
		default:
			return out, errorf("unknown flag %q", args[i])
		}
	}
	if strings.TrimSpace(out.statement) == "" {
		return out, errorf("--statement is required")
	}
	if details && !expects {
		return out, errorf("--tolerance and --horizon belong to an expected outcome; give its value with --expect")
	}
	if expects {
		out.expectation = &expect
	}
	return out, nil
}

func errorf(format string, args ...any) error {
	return NewUserError(format, args...)
}

func handleDecisionRecord(ctx context.Context, args []string) {
	ra, err := parseDecisionRecordArgs(args)
	if err != nil {
		exitWithMnemosError(false, err)
		return
	}
	id := ra.id
	if id == "" {
		gen, err := newID("dc_")
		if err != nil {
			exitWithMnemosError(false, NewSystemError(err, "generate decision id"))
			return
		}
		id = gen
	}
	d := domain.Decision{
		ID:           id,
		Statement:    ra.statement,
		Plan:         ra.plan,
		Reasoning:    ra.reasoning,
		RiskLevel:    domain.RiskLevel(ra.risk),
		Beliefs:      ra.beliefs,
		Alternatives: ra.alternatives,
		OutcomeID:    ra.outcomeID,
		DecidedBy:    ra.decidedBy,
		Scope:        ra.scope,
		ChosenAt:     ra.chosenAt,
	}
	w, err := openWriter(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeWriter(w)
	// Checked before the decision is written, so that one with an unusable
	// expected outcome is refused whole.
	expected, err := checkDecisionExpectationInput(ctx, w, d, ra.expectation)
	if err != nil {
		if msg, ok := userInputMessage(err.Error()); ok {
			exitWithMnemosError(false, NewUserError("%s", msg))
			return
		}
		exitWithMnemosError(false, NewSystemError(err, "check expected outcome"))
		return
	}
	refs, err := govwrite.CheckReferences(ctx, w.Conn(), d.ID, ra.refs)
	if err != nil {
		if domain.IsReferenceInputError(err) {
			exitWithMnemosError(false, NewUserError("--ref: %v", err))
			return
		}
		exitWithMnemosError(false, NewSystemError(err, "check references"))
		return
	}
	if _, err := w.Decision(ctx, d); err != nil {
		exitWithMnemosError(false, NewSystemError(err, "append decision"))
		return
	}
	if err := w.LinkDecision(ctx, d.ID, refs); err != nil {
		exitWithMnemosError(false, NewSystemError(err, "decision %s is recorded, its references are not", d.ID))
		return
	}
	out := map[string]any{"id": d.ID, "statement": d.Statement, "risk_level": d.RiskLevel}
	if expected != nil {
		if _, err := w.SetDecisionExpectation(ctx, *expected); err != nil {
			exitWithMnemosError(false, NewSystemError(err, "decision %s is recorded, its expected outcome is not", d.ID))
			return
		}
		out["has_expectation"] = true
	}
	emitJSON(out)
}

func handleDecisionList(args []string) {
	var risk, ref string
	var overdue, suggested bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--risk":
			if i+1 >= len(args) {
				exitWithMnemosError(false, NewUserError("--risk requires a value"))
				return
			}
			risk = args[i+1]
			i++
		case "--ref":
			if i+1 >= len(args) {
				exitWithMnemosError(false, NewUserError("--ref requires a value"))
				return
			}
			ref = args[i+1]
			i++
		case "--suggested":
			suggested = true
		case "--overdue":
			overdue = true
		default:
			exitWithMnemosError(false, NewUserError("unknown flag %q", args[i]))
			return
		}
	}
	if suggested && ref == "" {
		exitWithMnemosError(false, NewUserError("--suggested belongs to --ref"))
		return
	}
	ctx := context.Background()
	conn, err := openConn(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeConn(conn)
	var ds []domain.Decision
	if risk != "" {
		ds, err = conn.Decisions.ListByRiskLevel(ctx, risk)
	} else {
		ds, err = conn.Decisions.ListAll(ctx)
	}
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "list decisions"))
		return
	}
	if ref != "" {
		ds, err = decisionread.WithReference(ctx, conn, ds, ref, suggested)
		if domain.IsReferenceInputError(err) {
			exitWithMnemosError(false, NewUserError("--ref: %v", err))
			return
		}
		if err != nil {
			exitWithMnemosError(false, NewSystemError(err, "list decisions"))
			return
		}
	}
	read := decisionread.Read
	if overdue {
		read = decisionread.Overdue
	}
	out, err := read(ctx, conn, ds, time.Now().UTC(), nil)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "list decisions"))
		return
	}
	emitJSON(out)
}

func handleDecisionShow(args []string) {
	if len(args) == 0 {
		exitWithMnemosError(false, NewUserError("decision show requires an id"))
		return
	}
	ctx := context.Background()
	conn, err := openConn(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeConn(conn)
	showDecision(ctx, conn, args[0])
}

func showDecision(ctx context.Context, conn *store.Conn, id string) {
	d, err := conn.Decisions.GetByID(ctx, id)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "get decision"))
		return
	}
	out, err := decisionread.Read(ctx, conn, []domain.Decision{d}, time.Now().UTC(), nil)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "get decision"))
		return
	}
	emitJSON(out[0])
}

// handleDecisionObserve records the value that arrived for a decision's
// expected outcome.
func handleDecisionObserve(args []string) {
	if len(args) != 2 {
		exitWithMnemosError(false, NewUserError("usage: decision observe <decision-id> <value>"))
		return
	}
	observed, err := strconv.ParseFloat(args[1], 64)
	if err != nil {
		exitWithMnemosError(false, NewUserError("%q is not a number", args[1]))
		return
	}
	ctx := context.Background()
	w, err := openWriter(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeWriter(w)
	if _, err := observeDecision(ctx, w, args[0], observed); err != nil {
		if errors.Is(err, govwrite.ErrExpectationNotFound) {
			exitWithMnemosError(false, NewUserError("decision %s has no expected outcome", args[0]))
			return
		}
		exitWithMnemosError(false, NewSystemError(err, "record observed value"))
		return
	}
	emitJSON(map[string]any{"decision_id": args[0], "observed": observed})
}

func handleDecisionAttachOutcome(ctx context.Context, args []string) {
	if len(args) < 2 {
		exitWithMnemosError(false, NewUserError("usage: decision attach-outcome <decision-id> <outcome-id>"))
		return
	}
	w, err := openWriter(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeWriter(w)
	// The governed AttachOutcome both links the outcome and fires the
	// validates/refutes edges, replacing the prior inline AttachOutcome +
	// autoedge.OnDecisionOutcomeAttached pair.
	if _, err := w.Conn().Decisions.GetByID(ctx, args[0]); errors.Is(err, domain.ErrDecisionNotFound) {
		exitWithMnemosError(false, NewUserError("there is no decision %s", args[0]))
		return
	}
	if err := w.AttachOutcome(ctx, args[0], args[1], ""); err != nil {
		exitWithMnemosError(false, NewSystemError(err, "attach outcome"))
		return
	}
	emitJSON(map[string]string{"decision_id": args[0], "outcome_id": args[1]})
}

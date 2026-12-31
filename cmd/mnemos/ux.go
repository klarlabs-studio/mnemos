package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/embedding"
	"go.klarlabs.de/mnemos/internal/llm"
	"go.klarlabs.de/mnemos/internal/query"
	sqlitestore "go.klarlabs.de/mnemos/internal/store/sqlite"
)

func claimTypePriority(t domain.ClaimType) int {
	switch t {
	case domain.ClaimTypeDecision:
		return 0
	case domain.ClaimTypeFact:
		return 1
	default:
		return 2
	}
}

// useASCII returns true when the terminal likely cannot render Unicode/emoji.
func useASCII() bool {
	term := os.Getenv("TERM")
	lang := os.Getenv("LANG")
	if term == "dumb" || term == "linux" {
		return true
	}
	if lang != "" && !strings.Contains(strings.ToLower(lang), "utf") {
		return true
	}
	return false
}

// icon returns the Unicode icon or its ASCII fallback.
func icon(unicode, ascii string) string {
	if useASCII() {
		return ascii
	}
	return unicode
}

// printWelcome and printFirstRunHints are diagnostics, so they go to stderr:
// stdout carries the command's result, and a first run that prefixed
// `mnemos query`'s JSON with a banner made it unparseable.
func printWelcome() {
	fmt.Fprintln(os.Stderr, "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Fprintln(os.Stderr, "  Mnemos - Local-first knowledge engine")
	fmt.Fprintln(os.Stderr, "  Eliminating AI hallucination through evidence-backed claims")
	fmt.Fprintln(os.Stderr, "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "  Quick start:")
	fmt.Fprintln(os.Stderr, "    mnemos process --text \"Your text here\"")
	fmt.Fprintln(os.Stderr, "    mnemos query \"Your question\"")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "  Documentation: https://github.com/klarlabs-studio/mnemos")
	fmt.Fprintln(os.Stderr, "")
}

func printExtractionSummary(claims []domain.Claim, rels []domain.Relationship) {
	facts := 0
	decisions := 0
	hypotheses := 0
	contested := 0
	contradictions := 0

	for _, c := range claims {
		switch c.Type {
		case domain.ClaimTypeFact:
			facts++
		case domain.ClaimTypeDecision:
			decisions++
		case domain.ClaimTypeHypothesis:
			hypotheses++
		}
		if c.Status == domain.ClaimStatusContested {
			contested++
		}
	}

	for _, r := range rels {
		if r.Type == domain.RelationshipTypeContradicts {
			contradictions++
		}
	}

	warn := icon("⚠️", "(!)")

	fmt.Println("")
	fmt.Println("  Extraction Summary:")
	fmt.Println("  ┌──────────────────────────────┐")
	fmt.Printf("  │ Facts:          %-5d        │\n", facts)
	fmt.Printf("  │ Decisions:      %-5d        │\n", decisions)
	fmt.Printf("  │ Hypotheses:     %-5d        │\n", hypotheses)
	if contested > 0 {
		fmt.Printf("  │ Contested:      %-5d %s     │\n", contested, warn)
	}
	if contradictions > 0 {
		fmt.Printf("  │ Contradictions: %-5d %s     │\n", contradictions, warn)
	}
	fmt.Println("  └──────────────────────────────┘")
	fmt.Println("")

	printContradictions(claims, rels, contradictions)
}

const (
	// maxShownContradictions keeps the summary short; the count above it is whole.
	maxShownContradictions = 3
	maxShownClaimRunes     = 120
)

// clip shortens s to n characters, never inside one.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// printContradictions names both sides of the first contradictions, with the
// IDs `mnemos resolve` takes. A side stored by an earlier run has only its ID
// here.
func printContradictions(claims []domain.Claim, rels []domain.Relationship, total int) {
	if total == 0 {
		return
	}
	text := make(map[string]string, len(claims))
	for _, c := range claims {
		text[c.ID] = clip(c.Text, maxShownClaimRunes) + " "
	}
	fmt.Println("  Contradictions:")
	shown := 0
	for _, r := range rels {
		if r.Type != domain.RelationshipTypeContradicts {
			continue
		}
		if shown == maxShownContradictions {
			fmt.Printf("    ... and %d more\n", total-shown)
			break
		}
		shown++
		fmt.Printf("    %s %s(%s)\n", icon("•", "-"), text[r.FromClaimID], r.FromClaimID)
		fmt.Printf("      against %s(%s)\n", text[r.ToClaimID], r.ToClaimID)
	}
	fmt.Println("  To settle one: mnemos resolve <winner-id> --over <loser-id>")
	fmt.Println("")
}

// printQuality is `mnemos quality` for a person.
func printQuality(m query.MemoryQualityMetrics) {
	fmt.Println("Memory quality")
	fmt.Printf("  Claims:                 %d\n", m.TotalClaims)
	fmt.Printf("  Contested:              %d\n", m.ContestedCount)
	fmt.Printf("  Contradictions:         %d\n", m.ContradictionCount)
	fmt.Printf("  Stale:                  %d\n", m.StaleCount)
	fmt.Printf("  Average trust:          %.2f\n", m.AvgTrustScore)
	fmt.Printf("  Average confidence:     %.2f\n", m.AvgConfidence)
	fmt.Printf("  Citations per claim:    %.1f\n", m.AvgCitationCount)
}

// llmProviderName and embedProviderName name the provider in use, which the
// environment does not when a local Ollama was found.
func llmProviderName() string {
	cfg, err := llm.ConfigFromEnv()
	if err != nil {
		return "an unconfigured provider"
	}
	return string(cfg.Provider)
}

func embedProviderName() string {
	cfg, err := embedding.ConfigFromEnv()
	if err != nil {
		return "an unconfigured provider"
	}
	return string(cfg.Provider)
}

func printFirstRunHints() {
	bulb := icon("💡", "*")
	fmt.Fprintf(os.Stderr, "  %s Tips:\n", bulb)
	fmt.Fprintln(os.Stderr, "    - Use 'mnemos process --text <text>' for quick extraction")
	fmt.Fprintln(os.Stderr, "    - Use 'mnemos query <question>' to query your knowledge")
	fmt.Fprintln(os.Stderr, "    - Use '--run <id>' with query to scope to a specific run")
	fmt.Fprintln(os.Stderr, "")
}

// commands is the full set of top-level commands, used both for typo
// suggestions (suggestCommand) and as the single source of truth for what the
// dispatcher accepts. Keep in sync with the switch in main.go.
//
// "keep in sync" was the whole mechanism, and it failed: six dispatched
// commands drifted out of this list — `health` (the vitals entry point),
// `journal`, `predictive-error`, `classify-durability`, `float-back`, `global`
// — so `mnemos helth` suggested nothing at all. Nothing failed, because a
// missing entry has no correctness consequence; it only degrades the error
// message shown to a user who is already lost. Both directions are now a test
// failure (cli_commands_guard_test.go), which is what "keep in sync" needed to
// mean all along.
var commands = []string{
	"init", "setup", "doctor", "version",
	"mcp", "serve",
	"ingest", "extract", "relate", "process", "claim",
	"query", "entities", "extract-entities", "metrics", "quality", "curiosity", "audit",
	"health", "journal", "predictive-error",
	"decision", "action", "outcome", "incident",
	"synthesize", "lessons", "playbook", "export", "import", "history",
	"resolve", "trust", "verify", "reconsolidate",
	"user", "token", "agent", "repo-tenant",
	"registry", "push", "pull",
	"reset", "delete-claim", "delete-event", "retract-event", "unretract-event", "dependencies", "reembed", "recompute-trust", "recompute-contested",
	"recompute-half-life", "orphans", "classify-durability", "prune", "dedup", "consolidate",
	"sync-docs", "rebuild", "workspace", "float-back", "global", "hook", "vault",
}

// suggestCommand returns the closest known command to input, or "" if none is close.
func suggestCommand(input string) string {
	best := ""
	bestDist := 3 // max edit distance to suggest
	for _, cmd := range commands {
		d := levenshtein(input, cmd)
		if d < bestDist {
			bestDist = d
			best = cmd
		}
	}
	return best
}

func levenshtein(a, b string) int {
	la, lb := len(a), len(b)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr := make([]int, lb+1)
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			ins := curr[j-1] + 1
			del := prev[j] + 1
			sub := prev[j-1] + cost
			curr[j] = ins
			if del < curr[j] {
				curr[j] = del
			}
			if sub < curr[j] {
				curr[j] = sub
			}
		}
		prev = curr
	}
	return prev[lb]
}

func printIngestHint(runID string) {
	fmt.Fprintf(os.Stderr, "\nTip: Run 'mnemos extract --run %s' then 'mnemos relate' to make this content queryable,\n     or use 'mnemos process' for all-in-one.\n", runID)
}

// firstRunPending reports whether the brain dsn names has not been created
// yet, so the command about to run is its first (#627). It decides from the
// configured brain, not the default path: deciding from the default path told
// every user of a brain elsewhere ("First run detected") on every command.
// Only a local SQLite file can be checked without opening the store, so any
// other backend reports false rather than pay a query on every command.
func firstRunPending(dsn string) bool {
	path, ok := sqlitestore.FilePath(dsn)
	if !ok {
		return false
	}
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func printClaimPreview(claims []domain.Claim, maxDisplay int) {
	if len(claims) == 0 {
		return
	}

	// Sort: decisions first, then by confidence descending.
	sorted := make([]domain.Claim, len(claims))
	copy(sorted, claims)
	sort.Slice(sorted, func(i, j int) bool {
		ti, tj := claimTypePriority(sorted[i].Type), claimTypePriority(sorted[j].Type)
		if ti != tj {
			return ti < tj
		}
		return sorted[i].Confidence > sorted[j].Confidence
	})

	fmt.Println("  Top Claims:")
	for i := 0; i < len(sorted) && i < maxDisplay; i++ {
		c := sorted[i]
		typeIcon := icon("•", "-")
		switch c.Type {
		case domain.ClaimTypeDecision:
			typeIcon = icon("✓", "+")
		case domain.ClaimTypeHypothesis:
			typeIcon = icon("?", "?")
		case domain.ClaimTypeTestResult:
			typeIcon = icon("⚗", "T")
		}
		status := ""
		if c.Status == domain.ClaimStatusContested {
			status = " [CONFLICT]"
		}
		text := c.Text
		if len(text) > 50 {
			text = text[:47] + "..."
		}
		fmt.Printf("    %s %s%s\n", typeIcon, text, status)
	}
	if len(claims) > maxDisplay {
		fmt.Printf("    ... and %d more\n", len(claims)-maxDisplay)
	}
}

package main

import (
	"context"
	"path/filepath"
	"testing"

	"go.klarlabs.de/mnemos/internal/store"
)

// shadowPilotBrain pins a throwaway SQLite brain for one test and returns the
// facade MCP recall reads through, so remember (which opens its own writer from
// MNEMOS_DB_URL) and recall see the same store.
func shadowPilotBrain(t *testing.T) (context.Context, *store.Conn) {
	t.Helper()
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "shadow-pilot.db")
	t.Setenv("MNEMOS_DB_URL", dsn)
	conn, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return context.Background(), conn
}

func shadowPilotRecall(t *testing.T, ctx context.Context, query, runID string) mcpRecallOutput {
	t.Helper()
	mem, err := newLibraryMemory(ctx, "")
	if err != nil {
		t.Fatalf("build facade: %v", err)
	}
	defer func() { _ = mem.Close() }()
	out, err := mcpRecall(ctx, mem, mcpRecallInput{Query: query, RunID: runID, Limit: 5})
	if err != nil {
		t.Fatalf("recall %q: %v", query, err)
	}
	return out
}

// #598: a belief written through MCP remember must carry a computed trust
// score the moment it exists. remember wrote the claim and its evidence link
// through separate governed writes and never rescored, so the stored trust
// stayed at the column default 0 — indistinguishable, to a caller filtering
// by trust, from a belief whose evidence had been assessed as worthless.
func TestMCPRemember_FreshBeliefHasComputedTrust(t *testing.T) {
	ctx, conn := shadowPilotBrain(t)
	got, err := mcpRunRemember(ctx, "tester", mcpRememberInput{
		Text: "The example project is named Juniper.", Kind: "decision", Confidence: 0.95, RunID: "test",
	})
	if err != nil {
		t.Fatalf("remember: %v", err)
	}

	stored, err := conn.Claims.ListByIDs(ctx, []string{got.ClaimID})
	if err != nil || len(stored) != 1 {
		t.Fatalf("read back claim: %v (%d rows)", err, len(stored))
	}
	trust := stored[0].TrustScore
	// One fresh piece of evidence: trust is positive and no higher than the
	// asserted confidence (corroboration and freshness can only discount it).
	if trust <= 0 || trust > 0.95 {
		t.Fatalf("stored trust_score = %v, want in (0, 0.95]: a fresh evidenced belief must be scored on write", trust)
	}

	out := shadowPilotRecall(t, ctx, "What is the example project named?", "test")
	if len(out.Results) == 0 || out.Results[0].ClaimID != got.ClaimID {
		t.Fatalf("recall did not return the remembered belief: %+v", out.Results)
	}
	if out.Results[0].TrustScore != trust {
		t.Fatalf("recall trust_score = %v, stored %v: recall must report the stored trust", out.Results[0].TrustScore, trust)
	}
}

// #599: recall sufficiency over MCP remember + recall, on a fresh brain with no
// LLM or embedder. Sufficiency must follow the evidence for a belief, not the
// number of beliefs recalled: a single exact, well-evidenced answer is enough,
// while unrelated or weakly evidenced memory must still grade insufficient.
func TestMCPRecall_SufficiencyFollowsEvidenceNotBreadth(t *testing.T) {
	const (
		answer   = "The example project is named Juniper."
		question = "What is the example project named?"
	)
	// Lexically related beliefs that do not answer the question.
	unrelated := []string{
		"The example project kickoff meeting is on Monday.",
		"The example project budget is reviewed quarterly.",
		"The example project uses Go for its backend.",
		"The example project repository lives on GitHub.",
	}
	type belief struct {
		text string
		conf float64
	}
	weak := func(texts ...string) []belief {
		out := make([]belief, 0, len(texts))
		for _, s := range texts {
			out = append(out, belief{s, 0.3})
		}
		return out
	}
	strong := func(texts ...string) []belief {
		out := make([]belief, 0, len(texts))
		for _, s := range texts {
			out = append(out, belief{s, 0.95})
		}
		return out
	}

	cases := []struct {
		name           string
		beliefs        []belief
		question       string
		wantBeliefs    int // -1: any number
		wantSufficient bool
	}{
		{"single exact well-evidenced answer is sufficient", strong(answer), question, 1, true},
		// Negative: a question the brain holds nothing about must abstain. It used
		// to retrieve the only belief on the shared word "the" and grade it
		// sufficient.
		{"unrelated question abstains", strong(answer), "Which database does the billing service use?", 0, false},
		// Negative: a weakly evidenced answer stays insufficient on its own...
		{"weakly evidenced answer is insufficient", weak(answer), question, 1, false},
		// ...and recalling more beliefs alongside it must not change that.
		{"unrelated extra beliefs do not make a weak answer sufficient", weak(append([]string{answer}, unrelated...)...), question, 5, false},
		// Extra beliefs must not pull a well-evidenced answer under the floor.
		{"weak extras do not make a strong answer insufficient", append(strong(answer), weak(unrelated...)...), question, 5, true},
		{"several well-evidenced beliefs are sufficient", strong(append([]string{answer}, unrelated...)...), question, 5, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := shadowPilotBrain(t)
			for _, b := range tc.beliefs {
				if _, err := mcpRunRemember(ctx, "tester", mcpRememberInput{Text: b.text, Kind: "decision", Confidence: b.conf, RunID: "test"}); err != nil {
					t.Fatalf("remember %q: %v", b.text, err)
				}
			}
			out := shadowPilotRecall(t, ctx, tc.question, "test")
			suf := out.Sufficiency
			if suf == nil {
				t.Fatal("recall returned no sufficiency")
			}
			if tc.wantBeliefs >= 0 && len(out.Results) != tc.wantBeliefs {
				t.Fatalf("recall returned %d beliefs, want %d: %+v", len(out.Results), tc.wantBeliefs, out.Results)
			}
			if suf.Sufficient != tc.wantSufficient {
				t.Fatalf("sufficient = %v (confidence %.3f, floor %.2f, %d beliefs), want %v",
					suf.Sufficient, suf.Confidence, suf.Floor, suf.ClaimCount, tc.wantSufficient)
			}
			if suf.Floor != 0.35 {
				t.Fatalf("floor = %v, want the unchanged 0.35", suf.Floor)
			}
		})
	}
}

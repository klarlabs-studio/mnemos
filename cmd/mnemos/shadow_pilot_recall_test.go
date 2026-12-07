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

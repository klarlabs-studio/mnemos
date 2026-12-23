package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/ports"
	"go.klarlabs.de/mnemos/internal/store"
	"go.klarlabs.de/mnemos/internal/testdsn"
	"go.klarlabs.de/mnemos/internal/trust"
)

// #619: a scoped rescore read a belief's trust inputs before the transaction
// that writes its score, and the write updated by id alone. A second rescore
// that read newer inputs (a new source linked in between) and wrote first was
// then overwritten by the older score, which trust_computed_at called fresh.
//
// The test opens that window deterministically: when the first rescore (A)
// has read its inputs, a second writer (B) links an independent source and
// rescores. A waits for B at most raceWait, then writes. Whatever the order,
// the stored trust must be the score of the final inputs, which a clean
// rescore afterwards reproduces.
func TestRecomputeTrustForClaims_ConcurrentRescoreKeepsNewestInputs(t *testing.T) {
	const raceWait = 500 * time.Millisecond
	ctx := context.Background()
	conn := openRaceStore(t)
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	scoring := trust.Scorer(t0.Add(72 * time.Hour))
	appendEvent := func(id, content string, at time.Time) error {
		return conn.Events.Append(ctx, domain.Event{ID: id, RunID: "r", SchemaVersion: "v1", Content: content,
			SourceInputID: "in_" + id, Timestamp: at, IngestedAt: at, CreatedBy: "tester"})
	}
	if err := appendEvent("ev_race_1", "The first source says the queue drains every five minutes.", t0); err != nil {
		t.Fatal(err)
	}
	if err := conn.Claims.Upsert(ctx, []domain.Claim{{ID: "cl_race", Text: "The queue drains every five minutes",
		Type: domain.ClaimTypeFact, Confidence: 0.6, Status: domain.ClaimStatusActive, CreatedAt: t0, CreatedBy: "tester"}}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: "cl_race", EventID: "ev_race_1"}}); err != nil {
		t.Fatal(err)
	}
	scorer, ok := conn.Claims.(ports.ScopedTrustScorer)
	if !ok {
		t.Fatalf("%T is not a ScopedTrustScorer", conn.Claims)
	}
	ids := []string{"cl_race"}
	if _, err := scorer.RecomputeTrustForClaims(ctx, ids, scoring); err != nil {
		t.Fatal(err)
	}
	before := raceTrust(t, conn, "cl_race")

	// B reports the step it is on; A's window is measured from the moment B
	// reaches a step, so B counts as blocked only after sitting at one step
	// for raceWait, never because it had not started yet.
	const (
		stageAppend int32 = iota + 1
		stageLink
		stageRescore
		stageDone
	)
	var fired atomic.Bool
	var stage atomic.Int32
	var bErr error
	bFinished := make(chan struct{})
	trustInputsReadHook = func() {
		if !fired.CompareAndSwap(false, true) {
			return // B's own rescore
		}
		go func() {
			defer close(bFinished)
			stage.Store(stageAppend)
			bErr = appendEvent("ev_race_2", "An independent second source confirms the queue drains every five minutes.", t0.Add(24*time.Hour))
			if bErr == nil {
				stage.Store(stageLink)
				bErr = conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: "cl_race", EventID: "ev_race_2"}})
			}
			if bErr == nil {
				stage.Store(stageRescore)
				_, bErr = scorer.RecomputeTrustForClaims(ctx, ids, scoring)
			}
			stage.Store(stageDone)
		}()
		last, since, started := int32(0), time.Now(), time.Now()
		for {
			s := stage.Load()
			switch {
			case s == stageDone:
				return // B finished inside A's window: the overwrite case
			case s != last:
				last, since = s, time.Now()
			case s != 0 && time.Since(since) > raceWait:
				return // B is blocked behind A, as it must be once A holds the rows
			case s == 0 && time.Since(started) > 30*time.Second:
				t.Error("writer B never started")
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	// Runs before the store closes (cleanups run last-registered first): B
	// must be done before the hook is cleared and the store goes away, on the
	// failure path too.
	t.Cleanup(func() {
		if fired.Load() {
			select {
			case <-bFinished:
			case <-time.After(30 * time.Second):
				t.Error("writer B never finished")
			}
		}
		trustInputsReadHook = nil
	})

	if _, err := scorer.RecomputeTrustForClaims(ctx, ids, scoring); err != nil {
		t.Fatalf("rescore A: %v", err)
	}
	select {
	case <-bFinished:
		if bErr != nil {
			t.Fatalf("rescore B: %v", bErr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("rescore B never finished")
	}
	if !fired.Load() {
		t.Fatal("the read-to-write window was never reached")
	}
	got := raceTrust(t, conn, "cl_race")

	trustInputsReadHook = nil
	if _, err := scorer.RecomputeTrustForClaims(ctx, ids, scoring); err != nil {
		t.Fatal(err)
	}
	want := raceTrust(t, conn, "cl_race")
	if want == before {
		t.Fatalf("the second source did not change trust (%v): the test cannot tell a stale score from a fresh one", want)
	}
	if got != want {
		t.Fatalf("stored trust after the concurrent rescores = %v, want %v (the score of the final inputs); %v is the one-source score", got, want, before)
	}
}

// TestRecomputeTrustForClaims_DuplicateIDsScoredOnce: an id named more than
// once is scored and counted once (#620 review), across a chunk border too,
// since the ids are deduplicated before chunking.
func TestRecomputeTrustForClaims_DuplicateIDsScoredOnce(t *testing.T) {
	ctx := context.Background()
	conn := openRaceStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if err := conn.Events.Append(ctx, domain.Event{ID: "ev_dup", RunID: "r", SchemaVersion: "v1", Content: "Source of the duplicate.",
		SourceInputID: "in_dup", Timestamp: at, IngestedAt: at, CreatedBy: "tester"}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Claims.Upsert(ctx, []domain.Claim{{ID: "cl_dup", Text: "The duplicate belief holds", Type: domain.ClaimTypeFact,
		Confidence: 0.7, Status: domain.ClaimStatusActive, CreatedAt: at, CreatedBy: "tester"}}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: "cl_dup", EventID: "ev_dup"}}); err != nil {
		t.Fatal(err)
	}
	// One id per chunk, so the repeats fall on chunk borders.
	saved := trustRescoreChunk
	trustRescoreChunk = 1
	t.Cleanup(func() { trustRescoreChunk = saved })
	ids := []string{"cl_dup", "cl_dup", "cl_missing", "cl_dup"}
	n, err := conn.Claims.(ports.ScopedTrustScorer).RecomputeTrustForClaims(ctx, ids, trust.Scorer(at.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("scored %d, want 1: one stored belief, named three times", n)
	}
	if ids[0] != "cl_dup" || ids[2] != "cl_missing" {
		t.Fatalf("the caller's ids were reordered: %v", ids)
	}
}

func raceTrust(t *testing.T, conn *store.Conn, id string) float64 {
	t.Helper()
	got, err := conn.Claims.ListByIDs(context.Background(), []string{id})
	if err != nil || len(got) != 1 {
		t.Fatalf("read %s: %v (%d rows)", id, errors.Join(err), len(got))
	}
	return got[0].TrustScore
}

func openRaceStore(t *testing.T) *store.Conn {
	t.Helper()
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN not set; skipping the #619 rescore race test")
	}
	ns := fmt.Sprintf("mnemos_race_%d", time.Now().UnixNano())
	conn, err := store.Open(context.Background(), testdsn.WithNamespace(t, dsn, ns))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() {
		if db, ok := conn.Raw.(pgQuerier); ok {
			if _, err := db.ExecContext(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, ns)); err != nil {
				t.Errorf("drop race namespace: %v", err)
			}
		}
		_ = conn.Close()
	})
	return conn
}

// TestRescoreDoesNotBlockLinking: a rescore holds its rows FOR NO KEY UPDATE,
// which a new evidence link's foreign-key check (FOR KEY SHARE) does not wait
// for. FOR UPDATE did, so a writer linking two beliefs in one transaction
// could deadlock with a rescore holding them in the other order (#620
// review). While a rescore holds the row, a link to it must go through.
func TestRescoreDoesNotBlockLinking(t *testing.T) {
	ctx := context.Background()
	conn := openRaceStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, id := range []string{"ev_hold_1", "ev_hold_2"} {
		if err := conn.Events.Append(ctx, domain.Event{ID: id, RunID: "r", SchemaVersion: "v1", Content: "Source " + id + ".",
			SourceInputID: "in_" + id, Timestamp: at, IngestedAt: at, CreatedBy: "tester"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Claims.Upsert(ctx, []domain.Claim{{ID: "cl_hold", Text: "The held belief holds", Type: domain.ClaimTypeFact,
		Confidence: 0.7, Status: domain.ClaimStatusActive, CreatedAt: at, CreatedBy: "tester"}}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: "cl_hold", EventID: "ev_hold_1"}}); err != nil {
		t.Fatal(err)
	}
	var linkErr error
	linked := false
	trustInputsReadHook = func() {
		if linked {
			return
		}
		linked = true
		lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		linkErr = conn.Claims.UpsertEvidence(lctx, []domain.ClaimEvidence{{ClaimID: "cl_hold", EventID: "ev_hold_2"}})
	}
	t.Cleanup(func() { trustInputsReadHook = nil })
	if _, err := conn.Claims.(ports.ScopedTrustScorer).RecomputeTrustForClaims(ctx, []string{"cl_hold"}, trust.Scorer(at.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if !linked {
		t.Fatal("the rescore never reached its locked window")
	}
	if linkErr != nil {
		t.Fatalf("linking a belief a rescore holds: %v; the link waited on the rescore's row lock", linkErr)
	}
}

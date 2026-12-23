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

	var fired atomic.Bool
	bDone := make(chan error, 1)
	trustInputsReadHook = func() {
		if !fired.CompareAndSwap(false, true) {
			return // B's own rescore
		}
		go func() {
			err := appendEvent("ev_race_2", "An independent second source confirms the queue drains every five minutes.", t0.Add(24*time.Hour))
			if err == nil {
				err = conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: "cl_race", EventID: "ev_race_2"}})
			}
			if err == nil {
				_, err = scorer.RecomputeTrustForClaims(ctx, ids, scoring)
			}
			bDone <- err
		}()
		select {
		case err := <-bDone:
			bDone <- err // B finished inside A's window: the overwrite case
		case <-time.After(raceWait):
			// B is blocked behind A, as it must be once A holds the rows.
		}
	}
	t.Cleanup(func() { trustInputsReadHook = nil })

	if _, err := scorer.RecomputeTrustForClaims(ctx, ids, scoring); err != nil {
		t.Fatalf("rescore A: %v", err)
	}
	select {
	case err := <-bDone:
		if err != nil {
			t.Fatalf("rescore B: %v", err)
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

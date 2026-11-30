package query

import (
	"context"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
)

// TestAwaitWriteBacks_AnswerWaitsForSlowWriteBacks pins issue #587. A Hebbian
// write-back slower than retrievalWriteBackWait used to keep running after the
// answer returned, so a caller that measures the brain next (brainbench) raced
// it for the simulated clock. Under AwaitWriteBacks the answer must not return
// until the write-back has landed.
func TestAwaitWriteBacks_AnswerWaitsForSlowWriteBacks(t *testing.T) {
	now := time.Date(2026, 7, 12, 12, 0, 0, 0, time.UTC)
	const question = "alpha widget beta gamma"
	events := fakeEventRepo{events: []domain.Event{
		{ID: "ev_1", Content: "alpha widget beta gamma delta", Timestamp: now},
	}}
	claims := []domain.Claim{
		{ID: "c0", Text: "c0 content", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive, Confidence: 0.8, CreatedAt: now},
		{ID: "c1", Text: "c1 content", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive, Confidence: 0.8, CreatedAt: now},
	}
	edges := map[string][]domain.Relationship{}
	edge("r_0_1", domain.RelationshipTypeSupports, "c0", "c1", edges)
	recorder := &[][]string{}
	engine := NewEngine(events, fakeClaimRepo{claims: claims}, fakeRelationshipRepo{
		rels: edges, strengthenedWith: recorder,
		strengthenDelay: retrievalWriteBackWait + 200*time.Millisecond,
	})

	restore := AwaitWriteBacks()
	defer restore()
	if _, err := engine.AnswerWithOptions(context.Background(), question, AnswerOptions{Hebbian: true}); err != nil {
		t.Fatalf("AnswerWithOptions: %v", err)
	}
	// Read only after the answer returned: with the bounded wait this is a data
	// race with the still-running write-back, and the set is empty.
	if len(*recorder) != 1 {
		t.Fatalf("the write-back must have landed before the answer returned, got %d calls", len(*recorder))
	}
}

func TestAwaitWriteBacks_RestoreIsIdempotentAndNests(t *testing.T) {
	outer := AwaitWriteBacks()
	inner := AwaitWriteBacks()
	inner()
	inner()
	if writeBacksAwaited.Load() != 1 {
		t.Fatalf("after one inner restore (called twice) the outer install must still hold, count %d", writeBacksAwaited.Load())
	}
	outer()
	if writeBacksAwaited.Load() != 0 {
		t.Fatalf("all installs restored, count %d", writeBacksAwaited.Load())
	}
}

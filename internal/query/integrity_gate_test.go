package query

import (
	"context"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/ports"
)

// A belief with no stored source must not become answer support through the
// paths that do not start from a retrieved episode (#610): hop expansion and
// claim-level search. Its source-backed neighbour, reached the same way, must.
func TestRecall_ExcludesBeliefsWithoutAStoredSource(t *testing.T) {
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	seed := domain.Claim{ID: "cl_seed", Text: "Cache eviction is LRU", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive, Confidence: 0.9, CreatedAt: now}
	backed := domain.Claim{ID: "cl_backed", Text: "LRU suits our workload", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive, Confidence: 0.9, CreatedAt: now}
	orphan := domain.Claim{ID: "cl_orphan", Text: "LRU was chosen in 2019", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive, Confidence: 0.9, CreatedAt: now}
	dangling := domain.Claim{ID: "cl_dangling", Text: "LRU evicts cold cache keys", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive, Confidence: 0.9, CreatedAt: now}

	events := fakeEventRepo{events: []domain.Event{
		{ID: "ev_seed", RunID: "r", Content: "Seed event about cache eviction policy", Timestamp: now},
		{ID: "ev_backed", RunID: "r", Content: "Benchmark notes", Timestamp: now},
	}}
	repo := fakeClaimRepo{
		claims: []domain.Claim{seed},
		evidence: []domain.ClaimEvidence{
			{ClaimID: "cl_seed", EventID: "ev_seed"},
			{ClaimID: "cl_backed", EventID: "ev_backed"},
			{ClaimID: "cl_dangling", EventID: "ev_gone"}, // names a record that is not stored
		},
	}
	all := []domain.Claim{seed, backed, orphan, dangling}
	edge := func(id, to string) domain.Relationship {
		return domain.Relationship{ID: id, Type: domain.RelationshipTypeSupports, FromClaimID: "cl_seed", ToClaimID: to, CreatedAt: now}
	}
	r1, r2, r3 := edge("r1", "cl_backed"), edge("r2", "cl_orphan"), edge("r3", "cl_dangling")
	rels := fakeRelationshipRepo{rels: map[string][]domain.Relationship{
		"cl_seed": {r1, r2, r3}, "cl_backed": {r1}, "cl_orphan": {r2}, "cl_dangling": {r3},
	}}
	engine := NewEngine(events, hopFakeClaimRepo{fakeClaimRepo: repo, all: all}, rels)

	ans, err := engine.AnswerWithOptions(context.Background(), "cache eviction policy", AnswerOptions{Hops: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !recalled(ans, "cl_backed") {
		t.Fatalf("the source-backed neighbour was dropped: %v", claimIDs(ans.Claims))
	}
	for _, id := range []string{"cl_orphan", "cl_dangling"} {
		if recalled(ans, id) {
			t.Errorf("%s has no stored source but supports the answer", id)
		}
		if _, ok := ans.ClaimHopDistance[id]; ok {
			t.Errorf("%s left a hop distance for a belief not in the answer", id)
		}
	}
}

func TestRecall_ClaimSearchDoesNotAdmitAnOrphan(t *testing.T) {
	events, claims, evidence := widenFixture()
	claims = append(claims, domain.Claim{ID: "cl_orphan", Text: "Joanna used strawberry filling in the cake", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive, TrustScore: 0.6})
	e := NewEngine(fakeEventRepo{events: events}, eventScopedClaims{fakeClaimRepo{claims: claims, evidence: evidence}}, fakeRelationshipRepo{}).
		WithTextSearch(nil, fakeTextSearcher{hits: []ports.TextHit{{ID: "cl_orphan", Score: 10}, {ID: "cl_answer", Score: 9}}})
	ans, err := e.AnswerWithOptions(context.Background(), "What filling did Joanna use in the cake?", AnswerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if recalled(ans, "cl_orphan") {
		t.Fatal("a belief with no evidence was admitted by claim search")
	}
	if !recalled(ans, "cl_answer") {
		t.Fatal("the source-backed answer was dropped")
	}
}

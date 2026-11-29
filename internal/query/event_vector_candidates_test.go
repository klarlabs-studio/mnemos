package query

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"testing"

	"go.klarlabs.de/mnemos/internal/domain"
)

// #584: up to eventCosineExactLimit episodes, reading the vectors by id must
// give exactly the scores the whole-table read gave, and read only those
// episodes' vectors. A run-scoped recall is this case on every brain size.
func TestCosineEventScores_LookupMatchesCorpusScanBelowExactLimit(t *testing.T) {
	const model = "equiv-model-384"
	f := newEquivFixture(t, 200, model)
	ctx := context.Background()
	lister := f.fast.events
	all, err := lister.ListAll(ctx)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	sets := map[string][]domain.Event{
		"all":    all,
		"run":    all[20:60],
		"single": all[7:8],
	}
	repo := f.fast.embeddings.(*countingEmbeddingRepo)
	for _, q := range []string{"why is payments latency high?", "deploy rollback", "gardening"} {
		for name, set := range sets {
			t.Run(fmt.Sprintf("%s/%s", name, q), func(t *testing.T) {
				bm := f.fast.bm25EventScores(ctx, q, len(set)+answerEventLimit)
				want := f.corpus.cosineEventScores(ctx, q, set, bm)
				repo.reset()
				got := f.fast.cosineEventScores(ctx, q, set, bm)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("lookup path diverged\n got: %v\nwant: %v", got, want)
				}
				if repo.listByTypeCalls != 0 {
					t.Errorf("lookup path read the whole table %d times", repo.listByTypeCalls)
				}
				if repo.vectorsMaterialised != len(set) {
					t.Errorf("materialised %d vectors for %d episodes", repo.vectorsMaterialised, len(set))
				}
			})
		}
	}
}

// Above eventCosineExactLimit, recall scores the best BM25 episodes plus the
// evidence episodes of the question's nearest beliefs, and nothing else: no
// duplicates, nothing outside the episode set it was given.
func TestEventCosineCandidates_AboveExactLimitIsBM25PlusBeliefEvidence(t *testing.T) {
	const model = "equiv-model-384"
	f := newEquivFixture(t, 200, model)
	ctx := withQueryVectorMemo(context.Background())
	real, err := f.fast.events.ListAll(ctx)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	// Pad the set past the exact limit with episodes that have no vector.
	// The last real episode is left out of the set, so its evidence link
	// must be dropped.
	events := append([]domain.Event{}, real[:len(real)-1]...)
	for i := len(events); i <= eventCosineExactLimit; i++ {
		events = append(events, domain.Event{ID: fmt.Sprintf("pad-%06d", i)})
	}
	outside := real[len(real)-1].ID

	// BM25 scores for more episodes than eventCosineBM25K, padding included,
	// with ties at the cut so the id tie-break is exercised.
	bm := map[string]float64{}
	for i, ev := range events[:eventCosineBM25K+100] {
		bm[ev.ID] = float64(1000 - i/10)
	}
	bm[outside] = 1e9 // not in the set: must never be chosen

	q := "why is payments latency high?"
	got := f.fast.eventCosineCandidates(ctx, q, events, bm)

	want := map[string]struct{}{}
	for _, id := range topScoredIDs(bm, eventCosineBM25K+1) {
		if id != outside && len(want) < eventCosineBM25K {
			want[id] = struct{}{}
		}
	}
	hits, err := f.fast.topClaimVectorHits(ctx, q)
	if err != nil || len(hits) != claimCandidateK {
		t.Fatalf("top claim hits = %d, %v; want %d", len(hits), err, claimCandidateK)
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.ClaimID
	}
	links, err := f.fast.claims.ListEvidenceByClaimIDs(ctx, ids)
	if err != nil {
		t.Fatalf("evidence: %v", err)
	}
	for _, l := range links {
		if l.EventID != outside {
			want[l.EventID] = struct{}{}
		}
	}

	seen := map[string]struct{}{}
	for _, id := range got {
		if _, dup := seen[id]; dup {
			t.Errorf("candidate %s listed twice", id)
		}
		seen[id] = struct{}{}
	}
	if !reflect.DeepEqual(seen, want) {
		gotIDs, wantIDs := keys(seen), keys(want)
		t.Fatalf("candidates (%d) = %v\nwant (%d) = %v", len(gotIDs), gotIDs, len(wantIDs), wantIDs)
	}
	if len(got) >= len(events) {
		t.Fatalf("narrowing chose %d of %d episodes", len(got), len(events))
	}
}

// Episode ranking and candidate widening share one corpus-wide belief search
// per recall: on SQLite each such search reads every belief vector.
func TestTopClaimVectorHits_SearchesOncePerRecall(t *testing.T) {
	const model = "equiv-model-384"
	f := newEquivFixture(t, 200, model)
	repo := f.fast.embeddings.(*countingEmbeddingRepo)
	ctx := withQueryVectorMemo(context.Background())
	repo.reset()
	first, err := f.fast.topClaimVectorHits(ctx, "deploy rollback")
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.fast.topClaimVectorHits(ctx, "deploy rollback")
	if err != nil {
		t.Fatal(err)
	}
	if repo.searchCalls != 1 {
		t.Errorf("searched %d times in one recall, want 1", repo.searchCalls)
	}
	if !reflect.DeepEqual(first, again) {
		t.Errorf("memoised hits differ")
	}
}

func keys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

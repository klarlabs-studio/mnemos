package store_test

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/ports"
)

// seedLookupVectors writes claim vectors whose read order a full scan defines
// only through its tie-breaks: a frozen clock gives most rows the same
// created_at, several rows share one vector (equal similarities), one row is
// written first but stamped later, one belongs to another model, and an event
// row reuses a claim id. Returns the claim ids in write order.
func seedLookupVectors(t *testing.T, repo ports.EmbeddingRepository) []string {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	restore := clock.Install(func() time.Time { return at.Add(time.Second) })
	if err := repo.Upsert(ctx, "c-late", "claim", []float32{1, 0, 0}, "m", ""); err != nil {
		t.Fatalf("upsert c-late: %v", err)
	}
	restore()
	restore = clock.Install(func() time.Time { return at })
	defer restore()
	ids := []string{"c-late"}
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("c%02d", i)
		vec := []float32{1, float32(i % 3), 0} // i%3 repeats: equal similarities
		if err := repo.Upsert(ctx, id, "claim", vec, "m", ""); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
		ids = append(ids, id)
	}
	if err := repo.Upsert(ctx, "c-other", "claim", []float32{1, 0, 0}, "other-model", ""); err != nil {
		t.Fatalf("upsert c-other: %v", err)
	}
	if err := repo.Upsert(ctx, "c03", "event", []float32{0, 0, 1}, "m", ""); err != nil {
		t.Fatalf("upsert event: %v", err)
	}
	return append(ids, "c-other")
}

// #584: reading named vectors through the primary key must return exactly the
// rows a full read of the type would, filtered to those ids, in the same
// order where the full read defines one; and the candidate vector search,
// which now uses it, must agree with the full scan restricted to the
// candidates. Recall ordering depends on both, so "approximately" is a bug.
func TestEmbeddingLookup_MatchesFilteredFullRead(t *testing.T) {
	ctx := context.Background()
	for _, b := range openBackends(t) {
		lookup, ok := b.conn.Embeddings.(ports.EmbeddingLookup)
		if !ok {
			t.Fatalf("%s: embedding repository has no ListByEntityIDs", b.name)
		}
		searcher, ok := b.conn.Embeddings.(ports.ClaimSimilaritySearcher)
		if !ok {
			t.Fatalf("%s: embedding repository has no SearchClaimsByVector", b.name)
		}
		seedLookupVectors(t, b.conn.Embeddings)
		// Duplicates, a missing id and an id stored only as an event.
		ask := []string{"c07", "c-late", "c01", "c04", "c01", "missing", "c10", "c-other", "c03"}
		want := map[string]struct{}{}
		for _, id := range ask {
			want[id] = struct{}{}
		}

		full, err := b.conn.Embeddings.ListByEntityType(ctx, "claim")
		if err != nil {
			t.Fatalf("%s: full read: %v", b.name, err)
		}
		var wantIDs []string
		for _, rec := range full {
			if _, ok := want[rec.EntityID]; ok {
				wantIDs = append(wantIDs, rec.EntityID)
			}
		}
		got, err := lookup.ListByEntityIDs(ctx, "claim", ask)
		if err != nil {
			t.Fatalf("%s: lookup: %v", b.name, err)
		}
		gotIDs := make([]string, len(got))
		for i, rec := range got {
			gotIDs[i] = rec.EntityID
			if rec.EntityType != "claim" || len(rec.Vector) != 3 {
				t.Errorf("%s: lookup returned %s/%s with %d dims", b.name, rec.EntityID, rec.EntityType, len(rec.Vector))
			}
		}
		// SQLite's full read orders by (created_at, rowid); the other backends
		// promise no order for equal created_at, so compare those as sets.
		ordered := b.name == "sqlite"
		if !sameEmbeddingIDs(gotIDs, wantIDs, ordered) {
			t.Errorf("%s: lookup ids = %v, want %v (ordered=%v)", b.name, gotIDs, wantIDs, ordered)
		}
		if none, err := lookup.ListByEntityIDs(ctx, "claim", nil); err != nil || len(none) != 0 {
			t.Errorf("%s: lookup of no ids = %v, %v; want empty", b.name, none, err)
		}

		query := []float32{1, 0.5, 0}
		allHits, err := searcher.SearchClaimsByVector(ctx, query, nil, "m", 0, -2)
		if err != nil {
			t.Fatalf("%s: full search: %v", b.name, err)
		}
		var wantHits []string
		for _, h := range allHits {
			if _, ok := want[h.ClaimID]; ok {
				wantHits = append(wantHits, fmt.Sprintf("%s@%.6f", h.ClaimID, h.Similarity))
			}
		}
		candHits, err := searcher.SearchClaimsByVector(ctx, query, want, "m", 0, -2)
		if err != nil {
			t.Fatalf("%s: candidate search: %v", b.name, err)
		}
		gotHits := make([]string, len(candHits))
		for i, h := range candHits {
			gotHits[i] = fmt.Sprintf("%s@%.6f", h.ClaimID, h.Similarity)
		}
		if !sameEmbeddingIDs(gotHits, wantHits, ordered) {
			t.Errorf("%s: candidate hits = %v, want %v (ordered=%v)", b.name, gotHits, wantHits, ordered)
		}
		for i := 1; i < len(candHits); i++ {
			if candHits[i].Similarity > candHits[i-1].Similarity {
				t.Errorf("%s: candidate hits not sorted by similarity: %v", b.name, gotHits)
				break
			}
		}
	}
}

func sameEmbeddingIDs(got, want []string, ordered bool) bool {
	if len(got) != len(want) {
		return false
	}
	if !ordered {
		got = append([]string(nil), got...)
		want = append([]string(nil), want...)
		sort.Strings(got)
		sort.Strings(want)
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

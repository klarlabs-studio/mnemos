package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
)

func TestExpectations_ListByClaimIDsAcrossBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range openBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			if b.conn.Expectations == nil {
				t.Skip("no expectations on this backend")
			}
			horizon := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			want := domain.Expectation{ClaimID: "decision:dc-b", Predicted: 4, Tolerance: 1, Horizon: horizon, CreatedAt: horizon}
			observed := domain.Expectation{ClaimID: "decision:dc-a", Predicted: 1, Observed: 2, HasObservation: true, Resolved: true, CreatedAt: horizon}
			other := domain.Expectation{ClaimID: "decision:dc-c", CreatedAt: horizon}
			for _, e := range []domain.Expectation{want, observed, other} {
				if err := b.conn.Expectations.Upsert(ctx, e); err != nil {
					t.Fatal(err)
				}
			}

			// More ids than one SQLite statement takes, two of them twice.
			ids := []string{want.ClaimID, observed.ClaimID, want.ClaimID}
			for i := range 6000 {
				ids = append(ids, fmt.Sprintf("decision:none-%d", i))
			}
			ids = append(ids, observed.ClaimID)
			got, err := b.conn.Expectations.ListByClaimIDs(ctx, ids)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 || got[0].ClaimID != observed.ClaimID || got[1].ClaimID != want.ClaimID {
				t.Fatalf("got %+v, want dc-a and dc-b once each", got)
			}
			if !got[0].HasObservation || got[0].Observed != 2 || !got[0].Resolved {
				t.Errorf("observation lost: %+v", got[0])
			}
			if got[1].Predicted != 4 || got[1].Tolerance != 1 || !got[1].Horizon.Equal(horizon) || got[1].HasObservation {
				t.Errorf("fields lost: %+v", got[1])
			}
			if none, err := b.conn.Expectations.ListByClaimIDs(ctx, nil); err != nil || len(none) != 0 {
				t.Errorf("no ids: %v, %v", none, err)
			}
		})
	}
}

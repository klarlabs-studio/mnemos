package decisionread_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	"go.klarlabs.de/mnemos/internal/store"
	_ "go.klarlabs.de/mnemos/internal/store/sqlite"
)

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

func TestOverdue(t *testing.T) {
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	tests := []struct {
		name    string
		outcome string
		exp     *domain.Expectation
		want    bool
	}{
		{name: "no expected outcome"},
		{name: "horizon passed", exp: &domain.Expectation{Horizon: past}, want: true},
		{name: "horizon ahead", exp: &domain.Expectation{Horizon: future}},
		{name: "no horizon", exp: &domain.Expectation{}},
		{name: "value observed", exp: &domain.Expectation{Horizon: past, HasObservation: true, Observed: 3}},
		{name: "outcome attached", outcome: "oc_1", exp: &domain.Expectation{Horizon: past}},
	}
	ctx := context.Background()
	conn := openStore(t)
	var decisions []domain.Decision
	for _, tt := range tests {
		d := domain.Decision{ID: tt.name, OutcomeID: tt.outcome}
		decisions = append(decisions, d)
		if tt.exp != nil {
			tt.exp.ClaimID = domain.DecisionExpectationKey(d.ID)
			if err := conn.Expectations.Upsert(ctx, *tt.exp); err != nil {
				t.Fatal(err)
			}
		}
	}

	read, err := decisionread.WithExpectations(ctx, conn, decisions, now)
	if err != nil {
		t.Fatal(err)
	}
	overdue, err := decisionread.Overdue(ctx, conn, decisions, now)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, d := range overdue {
		listed[d.ID] = true
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := read[i]
			if got.ID != tt.name || (got.Expectation != nil) != (tt.exp != nil) {
				t.Fatalf("read %+v, expectation wanted: %v", got, tt.exp != nil)
			}
			if got.Expectation != nil && got.Expectation.Overdue != tt.want {
				t.Errorf("overdue = %v, want %v", got.Expectation.Overdue, tt.want)
			}
			if listed[tt.name] != tt.want {
				t.Errorf("listed as overdue = %v, want %v", listed[tt.name], tt.want)
			}
		})
	}
	if e := read[4].Expectation; e.Observed == nil || *e.Observed != 3 || e.Horizon == nil || !e.Horizon.Equal(past) {
		t.Errorf("observed value or horizon lost: %+v", e)
	}
}

// An empty list would say that nothing is overdue.
func TestOverdue_AStoreWithoutExpectationsSaysSo(t *testing.T) {
	conn := openStore(t)
	conn.Expectations = nil
	decisions := []domain.Decision{{ID: "dc_1"}}
	if _, err := decisionread.Overdue(context.Background(), conn, decisions, now); !errors.Is(err, govwrite.ErrExpectationsUnsupported) {
		t.Errorf("Overdue: %v", err)
	}
	if read, err := decisionread.WithExpectations(context.Background(), conn, decisions, now); err != nil || len(read) != 1 {
		t.Errorf("WithExpectations: %v, %v; reads must keep working", read, err)
	}
}

func openStore(t *testing.T) *store.Conn {
	t.Helper()
	conn, err := store.Open(context.Background(), "sqlite://"+filepath.Join(t.TempDir(), "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

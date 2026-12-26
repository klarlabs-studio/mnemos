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

	read, err := decisionread.WithExpectations(ctx, conn, decisions, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	overdue, err := decisionread.Overdue(ctx, conn, decisions, now, nil)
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
	if _, err := decisionread.Overdue(context.Background(), conn, decisions, now, nil); !errors.Is(err, govwrite.ErrExpectationsUnsupported) {
		t.Errorf("Overdue: %v", err)
	}
	if read, err := decisionread.WithExpectations(context.Background(), conn, decisions, now, nil); err != nil || len(read) != 1 {
		t.Errorf("WithExpectations: %v, %v; reads must keep working", read, err)
	}
}

// A restricted caller sees an expected outcome only when every belief under
// the decision lies in its runs.
func TestWithExpectations_StaysInTheCallersRuns(t *testing.T) {
	ctx := context.Background()
	conn := openStore(t)
	for _, run := range []string{"mine", "other"} {
		if err := conn.Events.Append(ctx, domain.Event{ID: "ev-" + run, RunID: run, SchemaVersion: "v1", Content: run,
			SourceInputID: "in-" + run, Timestamp: now, IngestedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := conn.Claims.Upsert(ctx, []domain.Claim{{ID: "cl-" + run, Text: run, Type: domain.ClaimTypeFact,
			Confidence: 0.5, Status: domain.ClaimStatusActive, CreatedAt: now}}); err != nil {
			t.Fatal(err)
		}
		if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: "cl-" + run, EventID: "ev-" + run}}); err != nil {
			t.Fatal(err)
		}
	}
	decisions := []domain.Decision{
		{ID: "dc-mine", Beliefs: []string{"cl-mine"}},
		{ID: "dc-both", Beliefs: []string{"cl-mine", "cl-other"}},
		{ID: "dc-none"},
	}
	for _, d := range decisions {
		if err := conn.Expectations.Upsert(ctx, domain.Expectation{
			ClaimID: domain.DecisionExpectationKey(d.ID), Horizon: now.Add(-time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		runs []string
		want int
	}{{nil, 3}, {[]string{"mine"}, 1}, {[]string{"mine", "other"}, 2}, {[]string{"third"}, 0}} {
		got, err := decisionread.Overdue(ctx, conn, decisions, now, tt.runs)
		if err != nil || len(got) != tt.want {
			t.Errorf("runs %v: %d overdue, %v; want %d", tt.runs, len(got), err, tt.want)
		}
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

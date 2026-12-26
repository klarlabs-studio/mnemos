// Package decisionread reads decisions together with the outcome they were
// expected to produce (ADR 0049), for every surface that shows them.
package decisionread

import (
	"context"
	"fmt"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	"go.klarlabs.de/mnemos/internal/runscope"
	"go.klarlabs.de/mnemos/internal/store"
)

// Decision is a decision and the outcome it was expected to produce, nil when
// none was given.
type Decision struct {
	domain.Decision
	Expectation *Expectation `json:",omitempty"`
}

// Expectation is a decision's expected outcome as a reader sees it.
type Expectation struct {
	Predicted float64
	Tolerance float64
	// Horizon is when the outcome should be judged.
	Horizon *time.Time `json:",omitempty"`
	// Observed is the value that arrived.
	Observed *float64 `json:",omitempty"`
	// Overdue is true when the horizon has passed and the decision has neither
	// an observed value nor an outcome.
	Overdue bool
}

// WithExpectations adds to each decision the outcome it was expected to
// produce. A store without expectations has none to add.
//
// runs is the caller's run allowlist, empty for a caller without one. An
// expected outcome is attributed to every belief the decision rests on, so a
// restricted caller sees it only when all of them lie in its runs, the rule
// for setting and observing one.
func WithExpectations(ctx context.Context, conn *store.Conn, decisions []domain.Decision, now time.Time, runs []string) ([]Decision, error) {
	stored, err := expectations(ctx, conn, decisions)
	if err != nil {
		return nil, err
	}
	out := make([]Decision, 0, len(decisions))
	for _, d := range decisions {
		read := Decision{Decision: d}
		e, ok := stored[d.ID]
		if ok {
			if ok, err = InRuns(ctx, conn, d.Beliefs, runs); err != nil {
				return nil, err
			}
		}
		if ok {
			read.Expectation = &Expectation{
				Predicted: e.Predicted, Tolerance: e.Tolerance,
				Overdue: d.OutcomeID == "" && e.PastHorizon(now),
			}
			if !e.Horizon.IsZero() {
				read.Expectation.Horizon = &e.Horizon
			}
			if e.HasObservation {
				read.Expectation.Observed = &e.Observed
			}
		}
		out = append(out, read)
	}
	return out, nil
}

// Overdue returns the decisions whose outcome should be known by now and is
// not. On a store without expectations it fails with
// [govwrite.ErrExpectationsUnsupported]: an empty list would say that nothing
// is overdue.
func Overdue(ctx context.Context, conn *store.Conn, decisions []domain.Decision, now time.Time, runs []string) ([]Decision, error) {
	if conn.Expectations == nil {
		return nil, govwrite.ErrExpectationsUnsupported
	}
	all, err := WithExpectations(ctx, conn, decisions, now, runs)
	if err != nil {
		return nil, err
	}
	out := make([]Decision, 0)
	for _, d := range all {
		if d.Expectation != nil && d.Expectation.Overdue {
			out = append(out, d)
		}
	}
	return out, nil
}

// InRuns reports whether every belief lies in runs. No beliefs means there is
// nothing to confine a restricted caller against, so the answer is no.
func InRuns(ctx context.Context, conn *store.Conn, beliefs, runs []string) (bool, error) {
	if len(runs) == 0 {
		return true, nil
	}
	for _, b := range beliefs {
		ok, err := runscope.ClaimAllowed(ctx, conn, b, runs)
		if err != nil {
			return false, fmt.Errorf("check run scope: %w", err)
		}
		if !ok {
			return false, nil
		}
	}
	return len(beliefs) > 0, nil
}

// expectations returns the stored expectations by decision id.
func expectations(ctx context.Context, conn *store.Conn, decisions []domain.Decision) (map[string]domain.Expectation, error) {
	if conn.Expectations == nil || len(decisions) == 0 {
		return nil, nil
	}
	keys := make([]string, len(decisions))
	for i, d := range decisions {
		keys[i] = domain.DecisionExpectationKey(d.ID)
	}
	found, err := conn.Expectations.ListByClaimIDs(ctx, keys)
	if err != nil {
		return nil, fmt.Errorf("read expected outcomes: %w", err)
	}
	out := make(map[string]domain.Expectation, len(found))
	for _, e := range found {
		if id, ok := e.DecisionID(); ok {
			out[id] = e
		}
	}
	return out, nil
}

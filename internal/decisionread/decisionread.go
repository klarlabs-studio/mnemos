// Package decisionread reads decisions together with the outcome they were
// expected to produce (ADR 0049) and with who decided, recorded and settled
// them (ADR 0052), for every surface that shows them.
package decisionread

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	// DecidedBy is who made the decision, as its recorder states it:
	// "person:<name>", "agent:<name>" or "unknown".
	DecidedBy string
	// StatedBy is who stated DecidedBy, nil when nobody is named.
	StatedBy *Writer `json:",omitempty"`
	// RecordedBy and RecordedAt are the first record, as mnemos saw it.
	RecordedBy Writer
	RecordedAt *time.Time `json:",omitempty"`
	// OutcomeBy is who attached the outcome, nil without one. OutcomeAt is nil
	// when that is unknown.
	OutcomeBy *Writer    `json:",omitempty"`
	OutcomeAt *time.Time `json:",omitempty"`
	// Versions counts the states the decision has had, this one included.
	Versions int
	// References are the task, pull request, commit or ADR it belongs to, oldest
	// first (ADR 0051).
	References  []Reference  `json:",omitempty"`
	Expectation *Expectation `json:",omitempty"`
}

// Reference is one piece of work a decision belongs to.
type Reference struct {
	// Kind is task, pull_request, commit or adr.
	Kind string
	Ref  string
	// Origin is given, or suggested when mnemos found it in the text and nobody
	// has confirmed it.
	Origin string
	By     Writer
	At     time.Time
}

// ReferenceChange is one change to a decision's references: given, suggested,
// accepted or removed.
type ReferenceChange struct {
	Change string
	Kind   string
	Ref    string
	By     Writer
	At     time.Time
}

// ReferenceHistory returns every change to a decision's references, oldest
// first, so that a removed link can still be seen.
func ReferenceHistory(ctx context.Context, conn *store.Conn, decisionID string) ([]ReferenceChange, error) {
	changes, err := conn.DecisionRefs.History(ctx, decisionID)
	if err != nil {
		return nil, fmt.Errorf("read reference history: %w", err)
	}
	out := make([]ReferenceChange, 0, len(changes))
	for _, c := range changes {
		out = append(out, ReferenceChange{Change: string(c.Change), Kind: string(c.Kind), Ref: c.Ref, By: WriterOf(c.By), At: c.At})
	}
	return out, nil
}

// WithReference keeps the decisions that carry the reference raw names, in their
// order. raw is "kind=ref", or "owner/repo#number" for a task or a pull request.
// A suggestion counts only when suggested is true.
func WithReference(ctx context.Context, conn *store.Conn, decisions []domain.Decision, raw string, suggested bool) ([]domain.Decision, error) {
	refs, err := domain.FindReference(raw)
	if err != nil {
		return nil, err
	}
	ids, err := conn.DecisionRefs.DecisionsWith(ctx, refs, suggested)
	if err != nil {
		return nil, fmt.Errorf("find decisions by reference: %w", err)
	}
	return slices.DeleteFunc(slices.Clone(decisions), func(d domain.Decision) bool { return !slices.Contains(ids, d.ID) }), nil
}

// Writer is who made a change, as far as mnemos could see.
type Writer struct {
	// Kind is person, agent, configured_user or unknown.
	Kind    string
	ID      string `json:",omitempty"`
	Session string `json:",omitempty"`
	ForUser string `json:",omitempty"`
}

// WriterOf returns by as readers see it.
func WriterOf(by domain.WrittenBy) Writer {
	by = by.OrUnknown()
	return Writer{Kind: string(by.Kind), ID: by.ID, Session: by.Session, ForUser: by.ForUser}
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

// Read adds to each decision where it came from and the outcome it was expected
// to produce. A store without expectations has none to add.
//
// runs is the caller's run allowlist, empty for a caller without one. An
// expected outcome is attributed to every belief the decision rests on, so a
// restricted caller sees it only when all of them lie in its runs, the rule
// for setting and observing one.
func Read(ctx context.Context, conn *store.Conn, decisions []domain.Decision, now time.Time, runs []string) ([]Decision, error) {
	out, err := withExpectations(ctx, conn, decisions, now, runs)
	if err != nil {
		return nil, err
	}
	return out, addOrigins(ctx, conn, out)
}

// addOrigins fills in who decided, recorded and settled each decision.
func addOrigins(ctx context.Context, conn *store.Conn, decisions []Decision) error {
	if len(decisions) == 0 {
		return nil
	}
	ids := make([]string, len(decisions))
	for i, d := range decisions {
		ids[i] = d.ID
	}
	refs, err := conn.DecisionRefs.List(ctx, ids)
	if err != nil {
		return fmt.Errorf("read references: %w", err)
	}
	stored, err := conn.Decisions.ListStoredVersions(ctx, ids)
	if err != nil {
		return fmt.Errorf("read decision versions: %w", err)
	}
	for i := range decisions {
		d := &decisions[i]
		versions := stored[d.ID]
		if n := len(versions); n > 0 && !versions[n-1].Unreadable && !versions[n-1].State.SameContent(d.Decision) {
			// Changed by a mnemos that keeps no versions, or between the two
			// reads. Reading both at one moment tells which.
			switch at, err := conn.Decisions.ListVersions(ctx, d.ID); {
			case err == nil:
				versions = at
			case !errors.Is(err, domain.ErrDecisionNotFound):
				return fmt.Errorf("read decision versions: %w", err)
			}
		} else {
			versions = domain.WithCurrentDecision(versions, d.Decision)
		}
		for _, r := range refs[d.ID] {
			d.References = append(d.References, Reference{Kind: string(r.Kind), Ref: r.Ref, Origin: string(r.Origin), By: WriterOf(r.By), At: r.At})
		}
		o := domain.OriginOf(d.Decision, versions)
		d.DecidedBy = d.Decision.DecidedBy.String()
		d.RecordedBy, d.RecordedAt = WriterOf(o.Recorded.By), known(o.Recorded.At)
		d.Versions = o.Versions
		if o.Stated != nil {
			by := WriterOf(o.Stated.By)
			d.StatedBy = &by
		}
		if o.Outcome != nil {
			by := WriterOf(o.Outcome.By)
			d.OutcomeBy, d.OutcomeAt = &by, known(o.Outcome.At)
		}
	}
	return nil
}

func known(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}

func withExpectations(ctx context.Context, conn *store.Conn, decisions []domain.Decision, now time.Time, runs []string) ([]Decision, error) {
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
	all, err := withExpectations(ctx, conn, decisions, now, runs)
	if err != nil {
		return nil, err
	}
	out := make([]Decision, 0)
	for _, d := range all {
		if d.Expectation != nil && d.Expectation.Overdue {
			out = append(out, d)
		}
	}
	return out, addOrigins(ctx, conn, out)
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

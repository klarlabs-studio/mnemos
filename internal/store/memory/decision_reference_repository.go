package memory

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
)

// DecisionReferenceRepository is the in-memory implementation of
// [ports.DecisionReferenceRepository].
type DecisionReferenceRepository struct {
	state *state
}

// Add links references to a decision by the rules of [domain.AddReferences].
func (r DecisionReferenceRepository) Add(_ context.Context, decisionID string, refs []domain.Reference, origin domain.ReferenceOrigin, by domain.WrittenBy) error {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	if _, ok := r.state.decisions[decisionID]; !ok {
		return fmt.Errorf("decision %s %w", decisionID, domain.ErrDecisionNotFound)
	}
	stored := r.state.decisionRefs[decisionID]
	save, history, err := domain.AddReferences(stored, refs, origin, by, clock.Now())
	if err != nil {
		return err
	}
	for _, ref := range save {
		stored = append(without(stored, ref.Reference), ref)
	}
	r.state.decisionRefs[decisionID] = stored
	r.state.decisionRefHistory[decisionID] = append(r.state.decisionRefHistory[decisionID], history...)
	return nil
}

// Remove takes a reference away. The history keeps that it was there.
func (r DecisionReferenceRepository) Remove(_ context.Context, decisionID string, ref domain.Reference, by domain.WrittenBy) error {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	if _, ok := r.state.decisions[decisionID]; !ok {
		return fmt.Errorf("decision %s %w", decisionID, domain.ErrDecisionNotFound)
	}
	stored := r.state.decisionRefs[decisionID]
	left := without(stored, ref)
	if len(left) == len(stored) {
		return fmt.Errorf("%w: decision %s has no %s", domain.ErrReferenceNotFound, decisionID, ref)
	}
	r.state.decisionRefs[decisionID] = left
	r.state.decisionRefHistory[decisionID] = append(r.state.decisionRefHistory[decisionID],
		domain.DecisionReferenceChange{Reference: ref, Change: domain.ReferenceWasRemoved, By: by.OrUnknown(), At: clock.Now().UTC()})
	return nil
}

func without(refs []domain.DecisionReference, ref domain.Reference) []domain.DecisionReference {
	return slices.DeleteFunc(slices.Clone(refs), func(other domain.DecisionReference) bool { return other.Reference == ref })
}

// List returns the references of each decision, oldest first.
func (r DecisionReferenceRepository) List(_ context.Context, decisionIDs []string) (map[string][]domain.DecisionReference, error) {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	out := make(map[string][]domain.DecisionReference, len(decisionIDs))
	for _, id := range decisionIDs {
		if refs := r.state.decisionRefs[id]; len(refs) > 0 {
			out[id] = slices.Clone(refs)
			slices.SortStableFunc(out[id], func(a, b domain.DecisionReference) int {
				return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.String(), b.String()))
			})
		}
	}
	return out, nil
}

// History returns every change to a decision's references, oldest first.
func (r DecisionReferenceRepository) History(_ context.Context, decisionID string) ([]domain.DecisionReferenceChange, error) {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	return append([]domain.DecisionReferenceChange{}, r.state.decisionRefHistory[decisionID]...), nil
}

// DecisionsWith returns the ids of the decisions that carry any of refs.
func (r DecisionReferenceRepository) DecisionsWith(_ context.Context, refs []domain.Reference, suggested bool) ([]string, error) {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	var out []string
	for id, stored := range r.state.decisionRefs {
		if slices.ContainsFunc(stored, func(s domain.DecisionReference) bool {
			return slices.Contains(refs, s.Reference) && (suggested || s.Origin == domain.ReferenceGiven)
		}) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

package memory

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
)

// DecisionRepository is the in-memory implementation of
// [ports.DecisionRepository].
type DecisionRepository struct {
	state *state
}

// Append records the decision, or records it again under its id by the rules of
// [domain.Decision.RecordedAgain], and keeps every state it has had.
func (r DecisionRepository) Append(_ context.Context, decision domain.Decision, by domain.WrittenBy) error {
	if err := decision.Validate(); err != nil {
		return fmt.Errorf("invalid decision: %w", err)
	}
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	if current := r.currentLocked(decision.ID); current != nil {
		return r.changeLocked(current, current.RecordedAgain(decision), domain.DecisionRevised, by)
	}
	first := decision
	first.CreatedBy, first.ChosenAt = actorOr(decision.CreatedBy), decision.ChosenAt.UTC()
	if first.CreatedAt.IsZero() {
		first.CreatedAt = clock.Now()
	}
	first.CreatedAt = first.CreatedAt.UTC()
	return r.changeLocked(nil, first, domain.DecisionRecorded, by)
}

// changeLocked stores after and the versions that account for it. The state
// lock is held.
func (r DecisionRepository) changeLocked(current *domain.Decision, after domain.Decision, change domain.DecisionChange, by domain.WrittenBy) error {
	var last *domain.DecisionVersion
	if stored := r.state.decisionVersions[after.ID]; len(stored) > 0 {
		last = &stored[len(stored)-1]
	}
	versions := domain.DecisionVersionsFor(current, last, after, change, by, clock.Now())
	if len(versions) == 0 {
		return nil
	}
	if current == nil {
		r.state.decisionOrder = append(r.state.decisionOrder, after.ID)
	}
	r.state.decisions[after.ID] = storedDecision{
		ID:              after.ID,
		Statement:       after.Statement,
		Plan:            after.Plan,
		Reasoning:       after.Reasoning,
		RiskLevel:       after.RiskLevel,
		Alternatives:    slices.Clone(after.Alternatives),
		OutcomeID:       after.OutcomeID,
		Scope:           after.Scope,
		ChosenAt:        after.ChosenAt,
		CreatedBy:       after.CreatedBy,
		CreatedAt:       after.CreatedAt,
		RefutedBeliefs:  slices.Clone(after.RefutedBeliefs),
		FailedOutcomeID: after.FailedOutcomeID,
		DecidedBy:       after.DecidedBy,
	}
	r.linkBeliefsLocked(after.ID, after.Beliefs)
	for _, v := range versions {
		v.State = cloneDecision(v.State)
		r.state.decisionVersions[after.ID] = append(r.state.decisionVersions[after.ID], v)
	}
	return nil
}

func (r DecisionRepository) linkBeliefsLocked(decisionID string, claimIDs []string) {
	if r.state.decisionBeliefs[decisionID] == nil {
		r.state.decisionBeliefs[decisionID] = map[string]struct{}{}
	}
	for _, cid := range claimIDs {
		r.state.decisionBeliefs[decisionID][cid] = struct{}{}
	}
}

// currentLocked returns the stored decision, nil when there is none.
func (r DecisionRepository) currentLocked(id string) *domain.Decision {
	stored, ok := r.state.decisions[id]
	if !ok {
		return nil
	}
	d := stored.toDomain()
	d.Beliefs = r.beliefsForLocked(id)
	return &d
}

// cloneDecision copies the lists, so that no caller can change a kept version.
func cloneDecision(d domain.Decision) domain.Decision {
	d.Beliefs, d.Alternatives, d.RefutedBeliefs = slices.Clone(d.Beliefs), slices.Clone(d.Alternatives), slices.Clone(d.RefutedBeliefs)
	return d
}

// ListVersions returns every state the decision has had, oldest first and the
// current one last.
func (r DecisionRepository) ListVersions(_ context.Context, decisionID string) ([]domain.DecisionVersion, error) {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	current := r.currentLocked(decisionID)
	if current == nil {
		return nil, fmt.Errorf("decision %s %w", decisionID, domain.ErrDecisionNotFound)
	}
	out := domain.WithCurrentDecision(slices.Clone(r.state.decisionVersions[decisionID]), *current)
	for i := range out {
		out[i].State = cloneDecision(out[i].State)
	}
	return out, nil
}

// ListStoredVersions returns the versions stored for each of the decisions.
func (r DecisionRepository) ListStoredVersions(_ context.Context, decisionIDs []string) (map[string][]domain.DecisionVersion, error) {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	out := make(map[string][]domain.DecisionVersion, len(decisionIDs))
	for _, id := range decisionIDs {
		versions := slices.Clone(r.state.decisionVersions[id])
		for i := range versions {
			versions[i].State = cloneDecision(versions[i].State)
		}
		if len(versions) > 0 {
			out[id] = versions
		}
	}
	return out, nil
}

// GetByID returns the decision plus its beliefs.
func (r DecisionRepository) GetByID(_ context.Context, id string) (domain.Decision, error) {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	stored, ok := r.state.decisions[id]
	if !ok {
		return domain.Decision{}, fmt.Errorf("decision %s %w", id, domain.ErrDecisionNotFound)
	}
	d := stored.toDomain()
	d.Beliefs = r.beliefsForLocked(id)
	return d, nil
}

// ListAll returns every decision newest-first by chosen_at.
func (r DecisionRepository) ListAll(_ context.Context) ([]domain.Decision, error) {
	return r.listFiltered(func(_ storedDecision) bool { return true }), nil
}

// ListByRiskLevel returns decisions matching the given risk level.
func (r DecisionRepository) ListByRiskLevel(_ context.Context, level string) ([]domain.Decision, error) {
	return r.listFiltered(func(s storedDecision) bool { return string(s.RiskLevel) == level }), nil
}

// AttachOutcome sets the decision's outcome. The one it replaces stays in the
// versions.
func (r DecisionRepository) AttachOutcome(_ context.Context, decisionID, outcomeID string, by domain.WrittenBy) error {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	current := r.currentLocked(decisionID)
	if current == nil {
		return fmt.Errorf("decision %s %w", decisionID, domain.ErrDecisionNotFound)
	}
	after := *current
	after.OutcomeID = outcomeID
	return r.changeLocked(current, after, domain.DecisionOutcomeAttached, by)
}

// CountAll returns the total number of decisions stored.
func (r DecisionRepository) CountAll(_ context.Context) (int64, error) {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	return int64(len(r.state.decisions)), nil
}

// Delete removes a decision and everything that names it, and adds the line that
// says so.
func (r DecisionRepository) Delete(_ context.Context, id string, by domain.WrittenBy) (domain.DeletedText, error) {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	if _, ok := r.state.decisions[id]; !ok {
		return "", fmt.Errorf("decision %s %w", id, domain.ErrDecisionNotFound)
	}
	delete(r.state.decisions, id)
	delete(r.state.decisionBeliefs, id)
	delete(r.state.decisionVersions, id)
	delete(r.state.decisionRefs, id)
	delete(r.state.decisionRefHistory, id)
	r.state.decisionOrder = slices.DeleteFunc(r.state.decisionOrder, func(other string) bool { return other == id })
	delete(r.state.expectations, domain.DecisionExpectationKey(id))
	delete(r.state.embeddings, embeddingKey{EntityID: id, EntityType: domain.RelEntityDecision})
	for key, relID := range r.state.entityRelKey {
		edge := r.state.entityRels[relID]
		if (edge.FromType == domain.RelEntityDecision && edge.FromID == id) || (edge.ToType == domain.RelEntityDecision && edge.ToID == id) {
			delete(r.state.entityRels, relID)
			delete(r.state.entityRelKey, key)
			r.state.entityRelOrder = slices.DeleteFunc(r.state.entityRelOrder, func(other string) bool { return other == relID })
		}
	}
	for incidentID, incident := range r.state.incidents {
		incident.DecisionIDs = slices.DeleteFunc(slices.Clone(incident.DecisionIDs), func(other string) bool { return other == id })
		r.state.incidents[incidentID] = incident
	}
	r.state.decisionDeletions = append(r.state.decisionDeletions, domain.DecisionDeletion{By: by.OrUnknown(), At: clock.Now().UTC()})
	return domain.DeletedTextGone, nil
}

// ListDeletions returns the lines Delete wrote, oldest first.
func (r DecisionRepository) ListDeletions(_ context.Context) ([]domain.DecisionDeletion, error) {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	return slices.Clone(r.state.decisionDeletions), nil
}

// DeleteAll wipes decisions + decision_beliefs.
func (r DecisionRepository) DeleteAll(_ context.Context) error {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	r.state.decisions = map[string]storedDecision{}
	r.state.decisionOrder = nil
	r.state.decisionBeliefs = map[string]map[string]struct{}{}
	r.state.decisionVersions = map[string][]domain.DecisionVersion{}
	r.state.decisionRefs = map[string][]domain.DecisionReference{}
	r.state.decisionRefHistory = map[string][]domain.DecisionReferenceChange{}
	return nil
}

// AppendBeliefs is idempotent on (decision_id, claim_id).
func (r DecisionRepository) AppendBeliefs(_ context.Context, decisionID string, claimIDs []string) error {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	if r.state.decisionBeliefs[decisionID] == nil {
		r.state.decisionBeliefs[decisionID] = map[string]struct{}{}
	}
	for _, cid := range claimIDs {
		r.state.decisionBeliefs[decisionID][cid] = struct{}{}
	}
	return nil
}

// ListBeliefs returns the claim ids that backed the decision.
func (r DecisionRepository) ListBeliefs(_ context.Context, decisionID string) ([]string, error) {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	return r.beliefsForLocked(decisionID), nil
}

func (r DecisionRepository) listFiltered(pred func(storedDecision) bool) []domain.Decision {
	r.state.mu.RLock()
	defer r.state.mu.RUnlock()
	out := make([]domain.Decision, 0, len(r.state.decisions))
	for _, id := range r.state.decisionOrder {
		s, ok := r.state.decisions[id]
		if !ok || !pred(s) {
			continue
		}
		d := s.toDomain()
		d.Beliefs = r.beliefsForLocked(id)
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ChosenAt.After(out[j].ChosenAt) })
	return out
}

func (r DecisionRepository) beliefsForLocked(decisionID string) []string {
	set := r.state.decisionBeliefs[decisionID]
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for cid := range set {
		out = append(out, cid)
	}
	sort.Strings(out)
	return out
}

type storedDecision struct {
	ID              string
	Statement       string
	Plan            string
	Reasoning       string
	RiskLevel       domain.RiskLevel
	Alternatives    []string
	OutcomeID       string
	Scope           domain.Scope
	ChosenAt        time.Time
	CreatedBy       string
	CreatedAt       time.Time
	RefutedBeliefs  []string
	FailedOutcomeID string
	DecidedBy       domain.DecidedBy
}

func (s storedDecision) toDomain() domain.Decision {
	return domain.Decision{
		ID:              s.ID,
		Statement:       s.Statement,
		Plan:            s.Plan,
		Reasoning:       s.Reasoning,
		RiskLevel:       s.RiskLevel,
		Alternatives:    append([]string(nil), s.Alternatives...),
		OutcomeID:       s.OutcomeID,
		Scope:           s.Scope,
		ChosenAt:        s.ChosenAt,
		CreatedBy:       s.CreatedBy,
		CreatedAt:       s.CreatedAt,
		RefutedBeliefs:  append([]string(nil), s.RefutedBeliefs...),
		FailedOutcomeID: s.FailedOutcomeID,
		DecidedBy:       s.DecidedBy,
	}
}

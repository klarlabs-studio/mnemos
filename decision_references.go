package mnemos

import (
	"context"
	"fmt"

	axidomain "go.klarlabs.de/axi/domain"

	"go.klarlabs.de/mnemos/internal/attribution"
	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
)

const (
	actionLinkDecision   = "link_decision"
	actionUnlinkDecision = "unlink_decision"
)

// linkDecisionInput adds references to a decision, or removes one.
type linkDecisionInput struct {
	DecisionID string
	Add        []domain.Reference
	Remove     domain.Reference
}

type linkDecisionExecutor struct {
	m      *memory
	remove bool
}

// Execute links or unlinks. The evidence row counts the references and does not
// name them: they can name private repositories.
func (e linkDecisionExecutor) Execute(ctx context.Context, input any, _ axidomain.CapabilityInvoker) (axidomain.ExecutionResult, []axidomain.EvidenceRecord, error) {
	in, ok := writeInput[linkDecisionInput](input)
	if !ok {
		return axidomain.ExecutionResult{}, nil, fmt.Errorf("link_decision: unexpected input type %T", input)
	}
	by, refs := attribution.FromSettings(ctx, e.m.actorID), e.m.conn.DecisionRefs
	value := map[string]any{"decision_id": in.DecisionID, "added": len(in.Add)}
	err := error(nil)
	if e.remove {
		value = map[string]any{"decision_id": in.DecisionID, "removed": 1}
		err = refs.Remove(ctx, in.DecisionID, in.Remove, by)
	} else {
		err = refs.Add(ctx, in.DecisionID, in.Add, domain.ReferenceGiven, by)
	}
	if err != nil {
		return axidomain.ExecutionResult{}, nil, err
	}
	return axidomain.ExecutionResult{Data: in.DecisionID, Summary: "changed the references of decision " + in.DecisionID},
		[]axidomain.EvidenceRecord{{Kind: "mnemos.decision_references", Source: evidenceSourceLibrary, Value: value}}, nil
}

// LinkDecision implements [Memory.LinkDecision].
func (m *memory) LinkDecision(ctx context.Context, id string, refs ...string) error {
	if _, err := m.conn.Decisions.GetByID(ctx, id); err != nil {
		return fmt.Errorf("mnemos: LinkDecision: %w", err)
	}
	add, err := govwrite.CheckReferences(ctx, m.conn, id, refs)
	if err != nil {
		return fmt.Errorf("mnemos: LinkDecision: %w", err)
	}
	if len(add) == 0 {
		return nil
	}
	_, err = dispatchWrite[string](ctx, m, actionLinkDecision, linkDecisionInput{DecisionID: id, Add: add})
	return err
}

// UnlinkDecision implements [Memory.UnlinkDecision].
func (m *memory) UnlinkDecision(ctx context.Context, id, ref string) error {
	parsed, err := domain.ParseReference(ref)
	if err != nil {
		return fmt.Errorf("mnemos: UnlinkDecision: %w", err)
	}
	_, err = dispatchWrite[string](ctx, m, actionUnlinkDecision, linkDecisionInput{DecisionID: id, Remove: parsed})
	return err
}

// DecisionReferenceHistory implements [Memory.DecisionReferenceHistory].
func (m *memory) DecisionReferenceHistory(ctx context.Context, id string) ([]DecisionReferenceChange, error) {
	if _, err := m.conn.Decisions.GetByID(ctx, id); err != nil {
		return nil, fmt.Errorf("mnemos: DecisionReferenceHistory: %w", err)
	}
	changes, err := decisionread.ReferenceHistory(ctx, m.conn, id)
	if err != nil {
		return nil, fmt.Errorf("mnemos: DecisionReferenceHistory: %w", err)
	}
	out := make([]DecisionReferenceChange, 0, len(changes))
	for _, c := range changes {
		out = append(out, DecisionReferenceChange{Change: c.Change, Kind: c.Kind, Ref: c.Ref, By: toDecisionWriter(c.By), At: c.At})
	}
	return out, nil
}

// ListDecisionsByReference implements [Memory.ListDecisionsByReference].
func (m *memory) ListDecisionsByReference(ctx context.Context, ref string, suggested bool, limit int) ([]Decision, error) {
	all, err := m.conn.Decisions.ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("mnemos: ListDecisionsByReference: %w", err)
	}
	found, err := decisionread.WithReference(ctx, m.conn, all, ref, suggested)
	if err != nil {
		return nil, fmt.Errorf("mnemos: ListDecisionsByReference: %w", err)
	}
	read, err := decisionread.Read(ctx, m.conn, capped(found, limit), clock.Now().UTC(), nil)
	if err != nil {
		return nil, fmt.Errorf("mnemos: ListDecisionsByReference: %w", err)
	}
	return toPublicDecisions(read), nil
}

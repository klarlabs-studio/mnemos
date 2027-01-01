package govwrite

import (
	"context"
	"fmt"
	"slices"

	axidomain "go.klarlabs.de/axi/domain"

	"go.klarlabs.de/mnemos/internal/attribution"
	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

// Links from a decision to its task, pull request, commit or ADR (ADR 0051).

type linkDecisionInput struct {
	DecisionID string
	References []domain.Reference
	Origin     domain.ReferenceOrigin
	By         domain.WrittenBy
}

type linkDecisionExecutor struct{ conn *store.Conn }

// Execute links the references and records an evidence row. The row counts them
// and does not name them: they can name private repositories.
func (e linkDecisionExecutor) Execute(ctx context.Context, input any, _ axidomain.CapabilityInvoker) (axidomain.ExecutionResult, []axidomain.EvidenceRecord, error) {
	in, ok := payload[linkDecisionInput](input)
	if !ok {
		return axidomain.ExecutionResult{}, nil, fmt.Errorf("link_decision: unexpected input %T", input)
	}
	if err := e.conn.DecisionRefs.Add(ctx, in.DecisionID, in.References, in.Origin, in.By); err != nil {
		return axidomain.ExecutionResult{}, nil, err
	}
	return axidomain.ExecutionResult{Data: in.DecisionID, Summary: fmt.Sprintf("linked decision %s", in.DecisionID)},
		ev("mnemos.write.decision_references", map[string]any{"decision_id": in.DecisionID, "count": len(in.References)}), nil
}

// LinkDecision links references to a stored decision. Nothing is linked when
// one of them is refused.
func (w *Writer) LinkDecision(ctx context.Context, decisionID string, refs []domain.Reference) error {
	return w.link(ctx, decisionID, refs, domain.ReferenceGiven)
}

// SuggestReferences links references that mnemos found in a decision's text,
// marked as suggested until somebody links them.
func (w *Writer) SuggestReferences(ctx context.Context, decisionID string, refs []domain.Reference) error {
	return w.link(ctx, decisionID, refs, domain.ReferenceSuggested)
}

func (w *Writer) link(ctx context.Context, decisionID string, refs []domain.Reference, origin domain.ReferenceOrigin) error {
	if len(refs) == 0 {
		return nil
	}
	_, err := dispatch[string](ctx, w, actionLinkDecision, linkDecisionInput{
		DecisionID: decisionID, References: refs, Origin: origin, By: attribution.From(ctx, ""),
	})
	return err
}

type unlinkDecisionInput struct {
	DecisionID string
	Reference  domain.Reference
	By         domain.WrittenBy
}

type unlinkDecisionExecutor struct{ conn *store.Conn }

// Execute takes the reference away and records an evidence row.
func (e unlinkDecisionExecutor) Execute(ctx context.Context, input any, _ axidomain.CapabilityInvoker) (axidomain.ExecutionResult, []axidomain.EvidenceRecord, error) {
	in, ok := payload[unlinkDecisionInput](input)
	if !ok {
		return axidomain.ExecutionResult{}, nil, fmt.Errorf("unlink_decision: unexpected input %T", input)
	}
	if err := e.conn.DecisionRefs.Remove(ctx, in.DecisionID, in.Reference, in.By); err != nil {
		return axidomain.ExecutionResult{}, nil, err
	}
	return axidomain.ExecutionResult{Data: in.DecisionID, Summary: fmt.Sprintf("unlinked a reference from decision %s", in.DecisionID)},
		ev("mnemos.write.decision_references", map[string]any{"decision_id": in.DecisionID, "removed": 1}), nil
}

// UnlinkDecision takes a reference away from a decision. The history keeps that
// it was there; only deleting the decision removes it without a trace.
func (w *Writer) UnlinkDecision(ctx context.Context, decisionID string, ref domain.Reference) error {
	_, err := dispatch[string](ctx, w, actionUnlinkDecision, unlinkDecisionInput{
		DecisionID: decisionID, Reference: ref, By: attribution.From(ctx, ""),
	})
	return err
}

// CheckReferences reads references in the form "kind=ref" and says whether the
// decision can take them, so that a caller learns it before anything is written.
// The decision need not be stored yet.
func CheckReferences(ctx context.Context, conn *store.Conn, decisionID string, raws []string) ([]domain.Reference, error) {
	if len(raws) == 0 {
		return nil, nil
	}
	refs := make([]domain.Reference, 0, len(raws))
	for _, raw := range raws {
		ref, err := domain.ParseReference(raw)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	stored, err := conn.DecisionRefs.List(ctx, []string{decisionID})
	if err != nil {
		return nil, fmt.Errorf("read references: %w", err)
	}
	if _, _, err := domain.AddReferences(stored[decisionID], refs, domain.ReferenceGiven, domain.WrittenBy{}, clock.Now()); err != nil {
		return nil, err
	}
	return refs, nil
}

// LinkByForm links references given as "kind=ref". What the caller has to
// correct comes back as one of the domain's errors; the kernel would flatten it.
func LinkByForm(ctx context.Context, w *Writer, decisionID string, raws []string) error {
	if _, err := w.Conn().Decisions.GetByID(ctx, decisionID); err != nil {
		return err
	}
	refs, err := CheckReferences(ctx, w.Conn(), decisionID, raws)
	if err != nil {
		return err
	}
	return w.LinkDecision(ctx, decisionID, refs)
}

// UnlinkByForm takes away the reference given as "kind=ref".
func UnlinkByForm(ctx context.Context, w *Writer, decisionID, raw string) error {
	ref, err := domain.ParseReference(raw)
	if err != nil {
		return err
	}
	if _, err := w.Conn().Decisions.GetByID(ctx, decisionID); err != nil {
		return err
	}
	stored, err := w.Conn().DecisionRefs.List(ctx, []string{decisionID})
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(stored[decisionID], func(s domain.DecisionReference) bool { return s.Reference == ref }) {
		return fmt.Errorf("%w: decision %s has no %s", domain.ErrReferenceNotFound, decisionID, ref)
	}
	return w.UnlinkDecision(ctx, decisionID, ref)
}

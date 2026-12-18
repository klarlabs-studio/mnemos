package govwrite

import (
	"context"
	"encoding/json"
	"fmt"

	axidomain "go.klarlabs.de/axi/domain"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/integrity"
	"go.klarlabs.de/mnemos/internal/pipeline"
	"go.klarlabs.de/mnemos/internal/store"
)

// Evidence repair (#610): reattach a belief left without evidence to its
// original source, only where integrity.PlanRepair verified that source.
//
// The executor re-verifies every requested link against the store as it is
// at write time (integrity.Recheck), so it links only what verifies now. A
// repaired belief is supported afterwards, so repeating the repair finds
// nothing to do and writes nothing: idempotent. Each link it adds is
// recorded in the journal (kind integrity.JournalKindEvidenceRepair, subject
// the belief id) with the source, the verification basis, who and why. It
// never deletes, never closes a link and never touches a belief whose
// evidence was withdrawn on purpose.

const actionRepairEvidence = "repair_evidence"

type repairEvidenceInput struct {
	Proposals []integrity.Proposal
	Note      domain.ChangeNote
}

// EvidenceRepairResult is what a governed repair did.
type EvidenceRepairResult struct {
	// Linked are the links written, each verified at write time.
	Linked []integrity.Proposal `json:"linked"`
	// Skipped are requested links that were not written, and why.
	Skipped []integrity.Unresolved `json:"skipped"`
}

type repairEvidenceExecutor struct{ conn *store.Conn }

// Execute re-verifies, links, rescores and journals.
func (e repairEvidenceExecutor) Execute(ctx context.Context, input any, _ axidomain.CapabilityInvoker) (axidomain.ExecutionResult, []axidomain.EvidenceRecord, error) {
	in, ok := payload[repairEvidenceInput](input)
	if !ok {
		return axidomain.ExecutionResult{}, nil, fmt.Errorf("repair_evidence: unexpected input %T", input)
	}
	res, err := repairEvidence(ctx, e.conn, in)
	if err != nil {
		return axidomain.ExecutionResult{}, nil, err
	}
	return axidomain.ExecutionResult{
		Data:    res,
		Summary: fmt.Sprintf("repaired evidence: linked %d, skipped %d", len(res.Linked), len(res.Skipped)),
	}, ev("mnemos.write.repair_evidence", map[string]any{
		"linked": len(res.Linked), "skipped": len(res.Skipped),
		"reason": in.Note.Reason, "changed_by": in.Note.ChangedBy,
	}), nil
}

func repairEvidence(ctx context.Context, conn *store.Conn, in repairEvidenceInput) (EvidenceRepairResult, error) {
	repos := integrity.Repos{Claims: conn.Claims, Events: conn.Events, Journal: conn.Journal}
	apply, skipped, err := integrity.Recheck(ctx, repos, in.Proposals)
	if err != nil {
		return EvidenceRepairResult{}, fmt.Errorf("re-verify proposals: %w", err)
	}
	res := EvidenceRepairResult{Linked: apply, Skipped: skipped}
	if len(apply) == 0 {
		return res, nil
	}
	if conn.Journal == nil {
		return EvidenceRepairResult{}, fmt.Errorf("this backend has no journal to record the repair in")
	}
	now := clock.Now().UTC()
	links := make([]domain.ClaimEvidence, 0, len(apply))
	entries := make([]domain.JournalEntry, 0, len(apply))
	for _, p := range apply {
		links = append(links, domain.ClaimEvidence{ClaimID: p.ClaimID, EventID: p.EventID, CreatedAt: now})
		data, err := json.Marshal(integrity.RepairRecord{
			ClaimID: p.ClaimID, EventID: p.EventID, SourceDocument: p.SourceDocument,
			Basis: p.Basis, RepairedAt: now, RepairedBy: in.Note.ChangedBy, Reason: in.Note.Reason,
		})
		if err != nil {
			return EvidenceRepairResult{}, fmt.Errorf("encode repair record: %w", err)
		}
		entries = append(entries, domain.JournalEntry{
			ID: integrity.RepairJournalID(p.ClaimID, p.EventID), At: now,
			Kind: integrity.JournalKindEvidenceRepair, SubjectID: p.ClaimID, Data: string(data),
		})
	}
	if err := conn.Claims.UpsertEvidence(ctx, links); err != nil {
		return EvidenceRepairResult{}, fmt.Errorf("link verified sources: %w", err)
	}
	ids := make([]string, 0, len(apply))
	for _, p := range apply {
		ids = append(ids, p.ClaimID)
	}
	if err := pipeline.RescoreTrust(ctx, conn, ids); err != nil {
		return EvidenceRepairResult{}, fmt.Errorf("rescore repaired beliefs: %w", err)
	}
	// Journal last, as retraction does: a failure before it leaves links a
	// re-run recognises as repaired, so it converges without a second record.
	if err := conn.Journal.Append(ctx, entries); err != nil {
		return EvidenceRepairResult{}, fmt.Errorf("record repair: %w", err)
	}
	return res, nil
}

// RepairEvidence links each proposal that still verifies at write time and
// records it in the journal. Proposals come from integrity.PlanRepair; the
// executor verifies them again rather than trusting the preview.
func (w *Writer) RepairEvidence(ctx context.Context, proposals []integrity.Proposal, note domain.ChangeNote) (EvidenceRepairResult, error) {
	if note.ChangedBy == "" {
		note.ChangedBy = domain.SystemUser
	}
	return dispatch[EvidenceRepairResult](ctx, w, actionRepairEvidence, repairEvidenceInput{Proposals: proposals, Note: note})
}

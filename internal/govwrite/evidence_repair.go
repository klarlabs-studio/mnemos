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
// The executor re-verifies every requested link against the store just before
// it writes (integrity.Recheck), so it links only what verifies then. It
// writes in three steps, each recoverable by a retry:
//
//  1. the journal record (kind integrity.JournalKindEvidenceRepair, subject
//     the belief id): the source, the verification basis, who and why. Its
//     id is deterministic, so a retry does not record the link twice.
//  2. the evidence link.
//  3. the trust rescore of the linked beliefs.
//
// The record comes first because it is the audit trail: once the link exists
// the belief is supported, and no later run would consider it again. A
// failure after the record and before the link leaves the belief
// missing_link, so a retry verifies and links it; the record is not doubled.
// A failure after the link leaves a recorded link, and a retry rescores it
// again (Rescored). There is no transaction around the three steps.
//
// It never deletes, never closes a link and never touches a belief whose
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
	// Rescored are requested links an earlier repair already wrote and
	// recorded; their beliefs' trust was rescored again, in case that repair
	// failed before rescoring.
	Rescored []integrity.Proposal `json:"rescored"`
	// Skipped are requested links that were not written, and why.
	Skipped []integrity.Unresolved `json:"skipped"`
}

type repairEvidenceExecutor struct{ conn *store.Conn }

// Execute re-verifies, journals, links and rescores.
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
		Summary: fmt.Sprintf("repaired evidence: linked %d, rescored %d, skipped %d", len(res.Linked), len(res.Rescored), len(res.Skipped)),
	}, ev("mnemos.write.repair_evidence", map[string]any{
		"linked": len(res.Linked), "rescored": len(res.Rescored), "skipped": len(res.Skipped),
		"reason": in.Note.Reason, "changed_by": in.Note.ChangedBy,
	}), nil
}

func repairEvidence(ctx context.Context, conn *store.Conn, in repairEvidenceInput) (EvidenceRepairResult, error) {
	repos := integrity.Repos{Claims: conn.Claims, Events: conn.Events, Journal: conn.Journal}
	rc, err := integrity.Recheck(ctx, repos, in.Proposals)
	if err != nil {
		return EvidenceRepairResult{}, fmt.Errorf("re-verify proposals: %w", err)
	}
	res := EvidenceRepairResult{Linked: rc.Apply, Rescored: rc.Repaired, Skipped: rc.Skipped}
	if len(rc.Apply) > 0 {
		if err := recordAndLink(ctx, conn, rc.Apply, in.Note); err != nil {
			return EvidenceRepairResult{}, err
		}
	}
	ids := make([]string, 0, len(rc.Apply)+len(rc.Repaired))
	for _, p := range append(append([]integrity.Proposal(nil), rc.Apply...), rc.Repaired...) {
		ids = append(ids, p.ClaimID)
	}
	if err := pipeline.RescoreTrust(ctx, conn, ids); err != nil {
		return EvidenceRepairResult{}, fmt.Errorf("rescore repaired beliefs: %w", err)
	}
	if err := markRescored(ctx, conn, append(append([]integrity.Proposal(nil), rc.Apply...), rc.Repaired...)); err != nil {
		return EvidenceRepairResult{}, err
	}
	return res, nil
}

// markRescored writes the completion row of each repaired link once its
// rescore finished, so integrity.PendingRescores finds an unfinished repair
// by the missing row instead of by comparing timestamps (#617).
func markRescored(ctx context.Context, conn *store.Conn, done []integrity.Proposal) error {
	if conn.Journal == nil || len(done) == 0 {
		return nil
	}
	now := clock.Now().UTC()
	entries := make([]domain.JournalEntry, 0, len(done))
	for _, p := range done {
		data, err := json.Marshal(integrity.RescoredRecord{ClaimID: p.ClaimID, EventID: p.EventID, RescoredAt: now})
		if err != nil {
			return fmt.Errorf("encode rescore record: %w", err)
		}
		entries = append(entries, domain.JournalEntry{
			ID: integrity.RescoredJournalID(p.ClaimID, p.EventID), At: now,
			Kind: integrity.JournalKindEvidenceRescored, SubjectID: p.ClaimID, Data: string(data),
		})
	}
	if err := conn.Journal.Append(ctx, entries); err != nil {
		return fmt.Errorf("record finished rescore: %w", err)
	}
	return nil
}

// recordAndLink journals each verified link and then writes it: the record
// first, so a link never exists without its audit record.
func recordAndLink(ctx context.Context, conn *store.Conn, apply []integrity.Proposal, note domain.ChangeNote) error {
	if conn.Journal == nil {
		return fmt.Errorf("this backend has no journal to record the repair in")
	}
	now := clock.Now().UTC()
	links := make([]domain.ClaimEvidence, 0, len(apply))
	entries := make([]domain.JournalEntry, 0, len(apply))
	for _, p := range apply {
		links = append(links, domain.ClaimEvidence{ClaimID: p.ClaimID, EventID: p.EventID, CreatedAt: now})
		data, err := json.Marshal(integrity.RepairRecord{
			ClaimID: p.ClaimID, EventID: p.EventID, SourceDocument: p.SourceDocument,
			Basis: p.Basis, RepairedAt: now, RepairedBy: note.ChangedBy, Reason: note.Reason, RescoreMarked: true,
		})
		if err != nil {
			return fmt.Errorf("encode repair record: %w", err)
		}
		entries = append(entries, domain.JournalEntry{
			ID: integrity.RepairJournalID(p.ClaimID, p.EventID), At: now,
			Kind: integrity.JournalKindEvidenceRepair, SubjectID: p.ClaimID, Data: string(data),
		})
	}
	if err := conn.Journal.Append(ctx, entries); err != nil {
		return fmt.Errorf("record repair: %w", err)
	}
	if err := conn.Claims.UpsertEvidence(ctx, links); err != nil {
		return fmt.Errorf("link verified sources: %w", err)
	}
	return nil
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

package integrity

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/extract"
	"go.klarlabs.de/mnemos/internal/ports"
)

var timeZero time.Time

// Repair reattaches evidence only where the belief's ORIGINAL source can be
// verified, and only for a belief with no evidence history at all
// (missing_link). The rules, each a refusal rather than a fallback:
//
//   - The belief must record its source (SourceDocument). Without one there
//     is no original to verify, only candidates to guess between.
//   - The episode must be a stored ingestion of that same source
//     (input_source_path equal to SourceDocument).
//   - The episode must state the belief: after normalization the belief is
//     one of the sentences extraction takes from the episode ([States]). Text
//     that merely occurs inside a sentence, as it does in a denial, a
//     condition or a quotation, is not verified, nor is a paraphrase.
//   - The episode must have been ingested no later than the belief was
//     created. A later ingestion cannot be where the belief came from.
//   - The episode must not be retracted.
//   - Exactly one episode may qualify. Two make the choice a guess.
//
// missing_source beliefs are never repaired: the record their link names is
// gone, and attaching another one would replace the original, not restore
// it. unsupported beliefs are never repaired: their evidence was withdrawn
// on purpose, and reattaching it would undo a retraction or a merge.

// Basis names the verification a proposal passed.
const Basis = "source_document+whole_sentence+ingested_before_belief+not_retracted+unique"

// Proposal is one evidence link a repair would add.
type Proposal struct {
	ClaimID        string `json:"claim_id"`
	EventID        string `json:"event_id"`
	SourceDocument string `json:"source_document"`
	Basis          string `json:"basis"`
}

// Unresolved is an ineligible belief a repair leaves as it is, and why.
type Unresolved struct {
	ClaimID string `json:"claim_id"`
	Class   Class  `json:"class"`
	Reason  string `json:"reason"`
}

// RepairPlan is what a repair would do. Computing it writes nothing.
type RepairPlan struct {
	Proposals  []Proposal   `json:"proposals"`
	Unresolved []Unresolved `json:"unresolved"`
}

// PlanRepair inspects the ineligible beliefs of rep and proposes a link for
// each one whose original source verifies. It only reads.
func PlanRepair(ctx context.Context, r Repos, rep Report) (RepairPlan, error) {
	var plan RepairPlan
	var candidates []string
	for _, e := range rep.Entries {
		switch e.Class {
		case ClassMissingLink:
			candidates = append(candidates, e.ClaimID)
		case ClassMissingSource:
			plan.Unresolved = append(plan.Unresolved, Unresolved{e.ClaimID, e.Class,
				"the linked source record is not stored; another record would replace the original, not restore it"})
		case ClassUnsupported:
			plan.Unresolved = append(plan.Unresolved, Unresolved{e.ClaimID, e.Class,
				"evidence was withdrawn on purpose (closed or retracted); a repair never undoes that"})
		}
	}
	if len(candidates) == 0 {
		return plan, nil
	}
	lister, ok := r.Events.(ports.EventSourceLister)
	if !ok {
		for _, id := range candidates {
			plan.Unresolved = append(plan.Unresolved, Unresolved{id, ClassMissingLink,
				"this backend cannot list episodes by source, so no source can be verified"})
		}
		return plan, nil
	}
	claims := map[string]domain.Claim{}
	for start := 0; start < len(candidates); start += idBatch {
		got, err := r.Claims.ListByIDs(ctx, candidates[start:min(len(candidates), start+idBatch)])
		if err != nil {
			return RepairPlan{}, fmt.Errorf("load beliefs: %w", err)
		}
		for _, c := range got {
			claims[c.ID] = c
		}
	}
	for _, id := range candidates {
		c, found := claims[id]
		if !found {
			plan.Unresolved = append(plan.Unresolved, Unresolved{id, ClassMissingLink, "belief is no longer stored"})
			continue
		}
		p, why, err := verifyOriginal(ctx, r, lister, c)
		if err != nil {
			return RepairPlan{}, err
		}
		if why != "" {
			plan.Unresolved = append(plan.Unresolved, Unresolved{id, ClassMissingLink, why})
			continue
		}
		plan.Proposals = append(plan.Proposals, p)
	}
	sort.Slice(plan.Unresolved, func(i, j int) bool { return plan.Unresolved[i].ClaimID < plan.Unresolved[j].ClaimID })
	return plan, nil
}

// verifyOriginal finds the one episode that verifies as c's original source.
// It returns a non-empty reason when none does.
func verifyOriginal(ctx context.Context, r Repos, lister ports.EventSourceLister, c domain.Claim) (Proposal, string, error) {
	// The recorded source is looked up exactly as stored: episodes record
	// input_source_path untrimmed, so trimming here would look up a different
	// string than the one recorded (#617). Only a blank value means none.
	doc := c.SourceDocument
	if strings.TrimSpace(doc) == "" {
		return Proposal{}, "the belief records no source document, so there is no original source to verify", nil
	}
	if c.CreatedAt.IsZero() {
		return Proposal{}, "the belief has no creation time, so no episode can be shown to precede it", nil
	}
	events, err := lister.ListBySourcePath(ctx, doc)
	if err != nil {
		return Proposal{}, "", fmt.Errorf("list episodes of the recorded source: %w", err)
	}
	if len(events) == 0 {
		return Proposal{}, "no stored episode records the belief's source document", nil
	}
	var matched []domain.Event
	for _, e := range events {
		if !e.IngestedAt.IsZero() && !e.IngestedAt.After(c.CreatedAt) && States(e.Content, c.Text) {
			matched = append(matched, e)
		}
	}
	if len(matched) == 0 {
		return Proposal{}, "no episode of the recorded source, ingested before the belief, states the belief verbatim", nil
	}
	stored := make(map[string]domain.Event, len(matched))
	for _, e := range matched {
		stored[e.ID] = e
	}
	retracted, err := retractedEvents(ctx, r.Journal, stored)
	if err != nil {
		return Proposal{}, "", err
	}
	var kept []domain.Event
	for _, e := range matched {
		if !retracted[e.ID] {
			kept = append(kept, e)
		}
	}
	switch len(kept) {
	case 0:
		return Proposal{}, "every episode of the recorded source that states the belief is retracted", nil
	case 1:
		return Proposal{ClaimID: c.ID, EventID: kept[0].ID, SourceDocument: doc, Basis: Basis}, "", nil
	default:
		return Proposal{}, fmt.Sprintf("%d episodes of the recorded source state the belief; choosing one would be a guess", len(kept)), nil
	}
}

// States reports whether content states text: after normalization, text is
// one of the sentences rule-based extraction takes from content, which are
// exactly the claims it yields from it ([extract.Sentences]). A word-bounded
// substring is not enough: "It is false that the queue drains every five
// minutes" contains "the queue drains every five minutes" and asserts the
// opposite.
func States(content, text string) bool {
	t := domain.NormalizeClaimText(text)
	if t == "" {
		return false
	}
	for _, s := range extract.Sentences(content) {
		if domain.NormalizeClaimText(s) == t {
			return true
		}
	}
	return false
}

// Recheck re-plans the given beliefs against the store as it is now and
// returns the proposals that still verify, plus the requested ones that no
// longer apply, with why. A proposal requested more than once is considered
// once.
//
// The governed repair calls it in the same executor, immediately before it
// writes, so what it links is what verified just before the write rather than
// when the preview was taken. No transaction covers both the check and the
// writes: a source retracted, or a link written, between them is not seen.
// Recheck reads the store, it does not lock it.
//
// A requested link that an earlier repair already wrote and recorded comes
// back in Repaired, not Skipped: that repair may have failed after linking,
// before trust was rescored, and the caller must rescore it again.
func Recheck(ctx context.Context, r Repos, want []Proposal) (Rechecked, error) {
	want = uniqueProposals(want)
	ids := make([]string, 0, len(want))
	for _, p := range want {
		ids = append(ids, p.ClaimID)
	}
	ids = sortedUnique(ids)
	var claims []domain.Claim
	var links []domain.ClaimEvidence
	for start := 0; start < len(ids); start += idBatch {
		chunk := ids[start:min(len(ids), start+idBatch)]
		got, err := r.Claims.ListByIDs(ctx, chunk)
		if err != nil {
			return Rechecked{}, fmt.Errorf("load beliefs: %w", err)
		}
		claims = append(claims, got...)
		ls, err := r.Claims.ListEvidenceByClaimIDs(ctx, chunk)
		if err != nil {
			return Rechecked{}, fmt.Errorf("load evidence: %w", err)
		}
		links = append(links, ls...)
	}
	rep, err := classifyAll(ctx, r, claims, links)
	if err != nil {
		return Rechecked{}, err
	}
	plan, err := PlanRepair(ctx, r, rep)
	if err != nil {
		return Rechecked{}, err
	}
	linked := make(map[[2]string]bool, len(links))
	for _, l := range links {
		linked[[2]string{l.ClaimID, l.EventID}] = true
	}
	recorded, err := repairRecords(ctx, r.Journal, ids)
	if err != nil {
		return Rechecked{}, err
	}
	current := make(map[string]Proposal, len(plan.Proposals))
	for _, p := range plan.Proposals {
		current[p.ClaimID] = p
	}
	ineligible := make(map[string]Class, len(rep.Entries))
	for _, e := range rep.Entries {
		ineligible[e.ClaimID] = e.Class
	}
	var out Rechecked
	for _, p := range want {
		if cur, ok := current[p.ClaimID]; ok && cur.EventID == p.EventID {
			out.Apply = append(out.Apply, cur)
			continue
		}
		class, still := ineligible[p.ClaimID]
		if !still {
			if linked[[2]string{p.ClaimID, p.EventID}] && recorded[[2]string{p.ClaimID, p.EventID}] {
				out.Repaired = append(out.Repaired, p)
				continue
			}
			out.Skipped = append(out.Skipped, Unresolved{p.ClaimID, ClassSupported, "already backed by a stored source, or no longer live; nothing to repair"})
			continue
		}
		out.Skipped = append(out.Skipped, Unresolved{p.ClaimID, class, "the proposed source does not verify as the belief's original source"})
	}
	return out, nil
}

// Rechecked is what [Recheck] found for the requested links.
type Rechecked struct {
	// Apply are the links that verify now and are not written yet.
	Apply []Proposal
	// Repaired are links an earlier repair already wrote and recorded.
	Repaired []Proposal
	// Skipped are requested links that do not apply, and why.
	Skipped []Unresolved
}

// repairJournalScan bounds the journal rows read per belief when the journal
// cannot list many subjects at once.
const repairJournalScan = 10000

// repairRecords returns the (belief, source) pairs the evidence_repair
// journal rows of the given beliefs record. A row is recognised by the pair
// its payload names, never by its id, so a row written under the old
// colon-joined id (ambiguous when an id contains a colon) counts only for the
// link it actually records (#617).
func repairRecords(ctx context.Context, journal ports.JournalRepository, claimIDs []string) (map[[2]string]bool, error) {
	out := map[[2]string]bool{}
	if journal == nil || len(claimIDs) == 0 {
		return out, nil
	}
	var rows []domain.JournalEntry
	if lister, ok := journal.(ports.JournalSubjectsLister); ok {
		got, err := lister.ListBySubjects(ctx, claimIDs, []string{JournalKindEvidenceRepair})
		if err != nil {
			return nil, fmt.Errorf("read repair records: %w", err)
		}
		rows = got
	} else {
		for _, id := range claimIDs {
			got, err := journal.ListBySubject(ctx, id, repairJournalScan)
			if err != nil {
				return nil, fmt.Errorf("read repair records: %w", err)
			}
			rows = append(rows, got...)
		}
	}
	for _, row := range rows {
		if rec, ok := decodeRepairRecord(row); ok && rec.ClaimID == row.SubjectID {
			out[[2]string{rec.ClaimID, rec.EventID}] = true
		}
	}
	return out, nil
}

// decodeRepairRecord reads an evidence_repair row's payload.
func decodeRepairRecord(row domain.JournalEntry) (RepairRecord, bool) {
	var rec RepairRecord
	if row.Kind != JournalKindEvidenceRepair || json.Unmarshal([]byte(row.Data), &rec) != nil || rec.ClaimID == "" || rec.EventID == "" {
		return RepairRecord{}, false
	}
	return rec, true
}

// uniqueProposals drops repeats of the same belief and source, keeping the
// first, in order.
func uniqueProposals(ps []Proposal) []Proposal {
	seen := make(map[[2]string]bool, len(ps))
	out := make([]Proposal, 0, len(ps))
	for _, p := range ps {
		k := [2]string{p.ClaimID, p.EventID}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	return out
}

// JournalKindEvidenceRepair is one journal row per evidence link a repair
// added, subject the belief id. The row is the audit record: which source,
// on what basis, when, by whom and why.
const JournalKindEvidenceRepair = "evidence_repair"

// JournalKindEvidenceRescored marks that the rescore after a repair
// finished: one row per repaired link, written once the belief's trust was
// recomputed. A repair record without one is a repair that failed between
// writing its link and rescoring (#617).
const JournalKindEvidenceRescored = "evidence_repair_rescored"

// RepairJournalID is the journal row id of one repaired link. It is
// deterministic, so the journal's idempotent-on-id append records a link once,
// however often a failed repair is retried. The belief id is length-prefixed,
// so ids containing a colon cannot collide: ("q:a", "x") and ("q", "a:x")
// joined with colons alone were one row id, and the second link was written
// without a record of its own (#617). Rows written under that old form are
// still read: records are recognised by the pair their payload names.
func RepairJournalID(claimID, eventID string) string {
	return pairID(JournalKindEvidenceRepair, claimID, eventID)
}

// RescoredJournalID is the id of the completion row of one repaired link.
func RescoredJournalID(claimID, eventID string) string {
	return pairID(JournalKindEvidenceRescored, claimID, eventID)
}

func pairID(kind, claimID, eventID string) string {
	return kind + ":" + strconv.Itoa(len(claimID)) + ":" + claimID + ":" + eventID
}

// repairRecordPage is how many evidence_repair rows [PendingRescores] reads
// per page.
var repairRecordPage = 5000

// repairRecordScan bounds the rows read on a journal that cannot page.
const repairRecordScan = 100000

// SetRepairRecordPageForTest sets the page size and returns a func restoring
// it, so a test can show paging without writing thousands of rows.
func SetRepairRecordPageForTest(n int) (restore func()) {
	prev := repairRecordPage
	repairRecordPage = n
	return func() { repairRecordPage = prev }
}

// PendingRescores returns the recorded repairs whose rescore did not finish:
// a repair that failed after it recorded the link, so the link may be written
// and its trust stale. Passing them to the governed repair again links what
// is still unlinked and rescores what is linked. It only reads.
//
// A record written with a completion marker (RescoreMarked) is pending until
// its completion row exists; no timestamps are compared. A record from before
// completion rows existed falls back to comparing the belief's trust time
// with the repair time at whole seconds, as before. Every record is read,
// page by page, on a journal that can page (ports.JournalKindPager); a
// journal that cannot is read up to repairRecordScan rows, newest first.
func PendingRescores(ctx context.Context, r Repos) ([]Proposal, error) {
	if r.Journal == nil {
		return nil, nil
	}
	rows, err := allRepairRows(ctx, r.Journal)
	if err != nil {
		return nil, err
	}
	var recs []RepairRecord
	var ids []string
	for _, row := range rows {
		rec, ok := decodeRepairRecord(row)
		if !ok {
			continue
		}
		recs = append(recs, rec)
		ids = append(ids, rec.ClaimID)
	}
	ids = sortedUnique(ids)
	done, err := rescoredPairs(ctx, r.Journal, ids)
	if err != nil {
		return nil, err
	}
	trustAt := make(map[string]time.Time, len(ids))
	for start := 0; start < len(ids); start += idBatch {
		got, err := r.Claims.ListByIDs(ctx, ids[start:min(len(ids), start+idBatch)])
		if err != nil {
			return nil, fmt.Errorf("load repaired beliefs: %w", err)
		}
		for _, c := range got {
			trustAt[c.ID] = c.TrustComputedAt
		}
	}
	var out []Proposal
	for _, rec := range recs {
		at, stored := trustAt[rec.ClaimID]
		if !stored {
			continue
		}
		if rec.RescoreMarked {
			if done[[2]string{rec.ClaimID, rec.EventID}] {
				continue
			}
		} else if !at.Before(rec.RepairedAt.Truncate(time.Second)) {
			continue
		}
		out = append(out, Proposal{ClaimID: rec.ClaimID, EventID: rec.EventID, SourceDocument: rec.SourceDocument, Basis: rec.Basis})
	}
	out = uniqueProposals(out)
	sort.Slice(out, func(i, j int) bool { return out[i].ClaimID < out[j].ClaimID })
	return out, nil
}

// allRepairRows reads every evidence_repair row, deduped by id.
func allRepairRows(ctx context.Context, journal ports.JournalRepository) ([]domain.JournalEntry, error) {
	pager, ok := journal.(ports.JournalKindPager)
	if !ok {
		rows, err := journal.List(ctx, JournalKindEvidenceRepair, repairRecordScan)
		if err != nil {
			return nil, fmt.Errorf("read repair records: %w", err)
		}
		return rows, nil
	}
	var out []domain.JournalEntry
	seen := map[string]bool{}
	for offset := 0; ; offset += repairRecordPage {
		page, err := pager.ListKindPage(ctx, JournalKindEvidenceRepair, offset, repairRecordPage)
		if err != nil {
			return nil, fmt.Errorf("read repair records: %w", err)
		}
		for _, row := range page {
			if !seen[row.ID] {
				seen[row.ID] = true
				out = append(out, row)
			}
		}
		if len(page) < repairRecordPage {
			return out, nil
		}
	}
}

// rescoredPairs returns the (belief, source) pairs whose completion row
// exists, for the given beliefs.
func rescoredPairs(ctx context.Context, journal ports.JournalRepository, claimIDs []string) (map[[2]string]bool, error) {
	out := map[[2]string]bool{}
	if len(claimIDs) == 0 {
		return out, nil
	}
	var rows []domain.JournalEntry
	if lister, ok := journal.(ports.JournalSubjectsLister); ok {
		got, err := lister.ListBySubjects(ctx, claimIDs, []string{JournalKindEvidenceRescored})
		if err != nil {
			return nil, fmt.Errorf("read rescore records: %w", err)
		}
		rows = got
	} else {
		for _, id := range claimIDs {
			got, err := journal.ListBySubject(ctx, id, repairJournalScan)
			if err != nil {
				return nil, fmt.Errorf("read rescore records: %w", err)
			}
			rows = append(rows, got...)
		}
	}
	for _, row := range rows {
		var m RescoredRecord
		if row.Kind == JournalKindEvidenceRescored && json.Unmarshal([]byte(row.Data), &m) == nil && m.ClaimID == row.SubjectID {
			out[[2]string{m.ClaimID, m.EventID}] = true
		}
	}
	return out, nil
}

// RescoredRecord is the payload of a completion row.
type RescoredRecord struct {
	ClaimID    string    `json:"claim_id"`
	EventID    string    `json:"event_id"`
	RescoredAt time.Time `json:"rescored_at"`
}

// RepairRecord is the journal payload of one repaired link.
type RepairRecord struct {
	ClaimID        string    `json:"claim_id"`
	EventID        string    `json:"event_id"`
	SourceDocument string    `json:"source_document"`
	Basis          string    `json:"basis"`
	RepairedAt     time.Time `json:"repaired_at"`
	RepairedBy     string    `json:"repaired_by"`
	Reason         string    `json:"reason,omitempty"`
	// RescoreMarked records that this repair writes a completion row
	// (JournalKindEvidenceRescored) once the rescore finishes, so a missing
	// row means the rescore did not finish. False on records written before
	// completion rows existed.
	RescoreMarked bool `json:"rescore_marked,omitempty"`
}

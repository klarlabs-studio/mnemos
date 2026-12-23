package integrity

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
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
	doc := strings.TrimSpace(c.SourceDocument)
	if doc == "" {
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
			if linked[[2]string{p.ClaimID, p.EventID}] && recorded[RepairJournalID(p.ClaimID, p.EventID)] {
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

// repairRecords returns the ids of the evidence_repair journal rows of the
// given beliefs.
func repairRecords(ctx context.Context, journal ports.JournalRepository, claimIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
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
		if row.Kind == JournalKindEvidenceRepair {
			out[row.ID] = true
		}
	}
	return out, nil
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

// RepairJournalID is the journal row id of one repaired link. It is
// deterministic, so the journal's idempotent-on-id append records a link once,
// however often a failed repair is retried.
func RepairJournalID(claimID, eventID string) string {
	return JournalKindEvidenceRepair + ":" + claimID + ":" + eventID
}

// repairRecordScan bounds the evidence_repair records [PendingRescores]
// reads, newest first.
const repairRecordScan = 100000

// PendingRescores returns the recorded repairs whose belief's trust was not
// computed since the record was written: a repair that failed after it
// recorded the link, so the link may be written and its trust stale. Passing
// them to the governed repair again links what is still unlinked and rescores
// what is linked. It only reads.
//
// Trust timestamps are compared at whole seconds, since not every backend
// stores finer ones; a belief rescored in the same second just before it was
// repaired is not reported.
func PendingRescores(ctx context.Context, r Repos) ([]Proposal, error) {
	if r.Journal == nil {
		return nil, nil
	}
	rows, err := r.Journal.List(ctx, JournalKindEvidenceRepair, repairRecordScan)
	if err != nil {
		return nil, fmt.Errorf("read repair records: %w", err)
	}
	var recs []RepairRecord
	var ids []string
	for _, row := range rows {
		var rec RepairRecord
		if row.Kind != JournalKindEvidenceRepair || json.Unmarshal([]byte(row.Data), &rec) != nil || rec.ClaimID == "" {
			continue
		}
		recs = append(recs, rec)
		ids = append(ids, rec.ClaimID)
	}
	ids = sortedUnique(ids)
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
		if !stored || !at.Before(rec.RepairedAt.Truncate(time.Second)) {
			continue
		}
		out = append(out, Proposal{ClaimID: rec.ClaimID, EventID: rec.EventID, SourceDocument: rec.SourceDocument, Basis: rec.Basis})
	}
	out = uniqueProposals(out)
	sort.Slice(out, func(i, j int) bool { return out[i].ClaimID < out[j].ClaimID })
	return out, nil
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
}

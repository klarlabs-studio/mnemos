package integrity

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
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
//   - The episode must state the belief: its normalized content contains the
//     normalized belief text on word boundaries. A paraphrase is not verified.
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
const Basis = "source_document+verbatim_text+ingested_before_belief+not_retracted+unique"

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

// States reports whether content states text: the normalized text occurs in
// the normalized content on word boundaries.
func States(content, text string) bool {
	t := domain.NormalizeClaimText(text)
	if t == "" {
		return false
	}
	return strings.Contains(" "+domain.NormalizeClaimText(content)+" ", " "+t+" ")
}

// Recheck re-plans the given beliefs against the store as it is now and
// returns the proposals that still verify, plus the requested ones that no
// longer apply, with why. The governed repair calls it inside the write, so
// what it links is what verifies at that instant, not what verified when the
// preview was taken, and a repeat of an applied repair finds nothing to do.
func Recheck(ctx context.Context, r Repos, want []Proposal) ([]Proposal, []Unresolved, error) {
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
			return nil, nil, fmt.Errorf("load beliefs: %w", err)
		}
		claims = append(claims, got...)
		ls, err := r.Claims.ListEvidenceByClaimIDs(ctx, chunk)
		if err != nil {
			return nil, nil, fmt.Errorf("load evidence: %w", err)
		}
		links = append(links, ls...)
	}
	rep, err := classifyAll(ctx, r, claims, links)
	if err != nil {
		return nil, nil, err
	}
	plan, err := PlanRepair(ctx, r, rep)
	if err != nil {
		return nil, nil, err
	}
	current := make(map[string]Proposal, len(plan.Proposals))
	for _, p := range plan.Proposals {
		current[p.ClaimID] = p
	}
	ineligible := make(map[string]Class, len(rep.Entries))
	for _, e := range rep.Entries {
		ineligible[e.ClaimID] = e.Class
	}
	var apply []Proposal
	var skipped []Unresolved
	for _, p := range want {
		if cur, ok := current[p.ClaimID]; ok && cur.EventID == p.EventID {
			apply = append(apply, cur)
			continue
		}
		class, still := ineligible[p.ClaimID]
		if !still {
			skipped = append(skipped, Unresolved{p.ClaimID, ClassSupported, "already backed by a stored source, or no longer live; nothing to repair"})
			continue
		}
		skipped = append(skipped, Unresolved{p.ClaimID, class, "the proposed source does not verify as the belief's original source"})
	}
	return apply, skipped, nil
}

// JournalKindEvidenceRepair is one journal row per evidence link a repair
// added, subject the belief id. The row is the audit record: which source,
// on what basis, when, by whom and why.
const JournalKindEvidenceRepair = "evidence_repair"

// RepairJournalID is the journal row id of one repaired link. It is
// deterministic, so the journal's idempotent-on-id append records a link once.
func RepairJournalID(claimID, eventID string) string {
	return JournalKindEvidenceRepair + ":" + claimID + ":" + eventID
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

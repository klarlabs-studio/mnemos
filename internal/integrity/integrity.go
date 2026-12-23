// Package integrity classifies whether each currently valid belief is backed
// by a stored source, and decides which beliefs are eligible to support an
// answer (#610).
//
// Every belief must trace to at least one episode (ErrClaimRequiresEvidence),
// so a live belief without one is an integrity failure, not a staleness
// question. Brain health counted them as one number (orphan_claims). This
// package separates the causes, because they call for different responses:
//
//   - missing_link: the belief has no evidence link and never had one that was
//     closed. Nothing records where it came from.
//   - missing_source: the belief has evidence links, but none of the linked
//     episodes is stored. The link names a source record that is gone.
//   - unsupported: the belief's evidence was explicitly withdrawn: every link
//     was closed (retraction, merge; ADR 0036 §8), or no linked episode is
//     stored and unretracted and at least one is retracted (ADR 0037).
//   - supported: at least one live link reaches a stored, unretracted episode.
//
// Only supported beliefs are answer-eligible. Nothing here deletes or
// rewrites anything: classification is read-only, and the history (closed
// links, the belief row itself) is reported as found. A repair
// ([PlanRepair]) reattaches evidence only to a source it can verify, and
// never guesses.
package integrity

import (
	"sort"

	"go.klarlabs.de/mnemos/internal/domain"
)

// Class is a belief's evidence-integrity outcome.
type Class string

// The integrity classes. See the package doc.
const (
	ClassSupported     Class = "supported"
	ClassMissingLink   Class = "missing_link"
	ClassMissingSource Class = "missing_source"
	ClassUnsupported   Class = "unsupported"
)

// AnswerEligible reports whether a belief of class c may count as
// answer-supporting evidence. Only a belief backed by a stored source is.
func (c Class) AnswerEligible() bool { return c == ClassSupported }

// ClosedLink is one closed evidence link, kept as history.
type ClosedLink struct {
	EventID  string `json:"event_id"`
	ClosedAt string `json:"closed_at"`
	ClosedBy string `json:"closed_by"`
	Reason   string `json:"reason,omitempty"`
}

// Entry is one live belief's classification and the facts that explain it.
type Entry struct {
	ClaimID        string `json:"claim_id"`
	Class          Class  `json:"class"`
	AnswerEligible bool   `json:"answer_eligible"`
	// Explanation says, in one sentence, why the belief has this class and
	// what that means for answers.
	Explanation string `json:"explanation"`
	// LiveLinks counts the belief's live evidence links, stored or not.
	LiveLinks int `json:"live_links"`
	// MissingEventIDs are linked episodes that are not stored.
	MissingEventIDs []string `json:"missing_event_ids,omitempty"`
	// RetractedEventIDs are linked episodes that are stored but retracted.
	RetractedEventIDs []string `json:"retracted_event_ids,omitempty"`
	// ClosedLinks is the belief's closed evidence history, oldest first.
	ClosedLinks []ClosedLink `json:"closed_links,omitempty"`
}

// Facts is what classification reads for one belief.
type Facts struct {
	ClaimID string
	// LiveEventIDs are the episodes the belief's live links name.
	LiveEventIDs []string
	// Stored reports whether an episode is stored.
	Stored func(eventID string) bool
	// Retracted reports whether a stored episode is retracted now.
	Retracted func(eventID string) bool
	// Closed is the belief's closed link history.
	Closed []domain.ClosedEvidence
}

// Classify decides one belief's class from its facts. It is pure.
func Classify(f Facts) Entry {
	e := Entry{ClaimID: f.ClaimID, LiveLinks: len(f.LiveEventIDs)}
	backed := 0
	for _, id := range sortedUnique(f.LiveEventIDs) {
		switch {
		case !f.Stored(id):
			e.MissingEventIDs = append(e.MissingEventIDs, id)
		case f.Retracted != nil && f.Retracted(id):
			e.RetractedEventIDs = append(e.RetractedEventIDs, id)
		default:
			backed++
		}
	}
	closed := append([]domain.ClosedEvidence(nil), f.Closed...)
	sort.SliceStable(closed, func(i, j int) bool { return closed[i].ClosedAt.Before(closed[j].ClosedAt) })
	for _, c := range closed {
		e.ClosedLinks = append(e.ClosedLinks, ClosedLink{
			EventID: c.EventID, ClosedAt: c.ClosedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
			ClosedBy: c.ClosedBy, Reason: c.Reason,
		})
	}
	switch {
	case backed > 0:
		e.Class = ClassSupported
		e.Explanation = "backed by a stored source; eligible to support answers"
	case len(e.RetractedEventIDs) > 0 && len(e.MissingEventIDs) > 0:
		e.Class = ClassUnsupported
		e.Explanation = "every linked source is either retracted or not stored; excluded from answer support, history kept"
	case len(e.RetractedEventIDs) > 0:
		e.Class = ClassUnsupported
		e.Explanation = "every linked source is retracted; excluded from answer support, history kept"
	case len(e.MissingEventIDs) > 0:
		e.Class = ClassMissingSource
		e.Explanation = "linked source record is not stored; excluded from answer support until the source is verified"
	case len(e.ClosedLinks) > 0:
		e.Class = ClassUnsupported
		e.Explanation = "every evidence link was closed; excluded from answer support, history kept"
	default:
		e.Class = ClassMissingLink
		e.Explanation = "no evidence link recorded; excluded from answer support until the original source is verified"
	}
	e.AnswerEligible = e.Class.AnswerEligible()
	return e
}

// Live reports whether a belief is in the population integrity measures:
// currently valid, not archived and not deprecated, as brain health counts
// orphan_claims.
func Live(c domain.Claim) bool {
	return c.IsCurrent() && c.Status != domain.ClaimStatusDeprecated
}

func sortedUnique(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

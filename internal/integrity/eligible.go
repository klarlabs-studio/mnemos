package integrity

import (
	"context"
	"fmt"

	"go.klarlabs.de/mnemos/internal/domain"
)

// EvidenceLister reads beliefs' live evidence links.
type EvidenceLister interface {
	ListEvidenceByClaimIDs(ctx context.Context, claimIDs []string) ([]domain.ClaimEvidence, error)
}

// EventLister reads stored episodes by id. Recall passes its own view, which
// already hides retracted episodes and those outside an as-of instant, so
// "stored" there means "stored and in force for this read".
type EventLister interface {
	ListByIDs(ctx context.Context, ids []string) ([]domain.Event, error)
}

// AnswerEligible keeps the beliefs that are backed by at least one live
// evidence link to an episode events returns, in their original order. It is
// the answer-support gate for beliefs that reach recall without coming from a
// retrieved episode (claim-level candidates, hop expansion): a belief with no
// link, with links only to episodes that are gone, or only to retracted ones
// is left out. The belief itself is untouched; the integrity inventory
// reports it with its class and why it is excluded.
func AnswerEligible(ctx context.Context, evidence EvidenceLister, events EventLister, claims []domain.Claim) ([]domain.Claim, error) {
	if len(claims) == 0 {
		return claims, nil
	}
	ids := make([]string, len(claims))
	for i, c := range claims {
		ids[i] = c.ID
	}
	links, err := evidence.ListEvidenceByClaimIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list evidence: %w", err)
	}
	var eventIDs []string
	for _, l := range links {
		eventIDs = append(eventIDs, l.EventID)
	}
	eventIDs = sortedUnique(eventIDs)
	stored := map[string]struct{}{}
	for start := 0; start < len(eventIDs); start += idBatch {
		got, err := events.ListByIDs(ctx, eventIDs[start:min(len(eventIDs), start+idBatch)])
		if err != nil {
			return nil, fmt.Errorf("list linked sources: %w", err)
		}
		for _, e := range got {
			stored[e.ID] = struct{}{}
		}
	}
	backed := map[string]struct{}{}
	for _, l := range links {
		if _, ok := stored[l.EventID]; ok {
			backed[l.ClaimID] = struct{}{}
		}
	}
	out := make([]domain.Claim, 0, len(claims))
	for _, c := range claims {
		if _, ok := backed[c.ID]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

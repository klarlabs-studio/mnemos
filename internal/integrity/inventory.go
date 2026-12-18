package integrity

import (
	"context"
	"fmt"
	"sort"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/ports"
	"go.klarlabs.de/mnemos/internal/retraction"
)

// Totals is the safe aggregate view of an inventory: counts only, no belief
// text, no source content, no ids.
type Totals struct {
	Live           int `json:"live"`
	Supported      int `json:"supported"`
	MissingLink    int `json:"missing_link"`
	MissingSource  int `json:"missing_source"`
	Unsupported    int `json:"unsupported"`
	Ineligible     int `json:"answer_ineligible"`
	DanglingLinks  int `json:"dangling_links"`
	RetractedLinks int `json:"retracted_links"`
	ClosedLinks    int `json:"closed_links"`
}

// Report is a read-only integrity inventory of the live beliefs.
type Report struct {
	Totals Totals `json:"totals"`
	// Entries lists every answer-ineligible live belief, ordered by class
	// then claim id. Supported beliefs are counted, not listed.
	Entries []Entry `json:"entries"`
}

// Repos is what the inventory reads. It only ever reads.
type Repos struct {
	Claims  ports.ClaimRepository
	Events  ports.EventRepository
	Journal ports.JournalRepository
}

// idBatch bounds the ids in one ListByIDs/ListClosedEvidenceByClaimIDs call.
const idBatch = 500

// Inventory classifies every live belief. It writes nothing.
func Inventory(ctx context.Context, r Repos) (Report, error) {
	claims, err := r.Claims.ListAll(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("list beliefs: %w", err)
	}
	links, err := r.Claims.ListAllEvidence(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("list evidence: %w", err)
	}
	return classifyAll(ctx, r, claims, links)
}

func classifyAll(ctx context.Context, r Repos, claims []domain.Claim, links []domain.ClaimEvidence) (Report, error) {
	live := make(map[string]struct{}, len(claims))
	for _, c := range claims {
		if Live(c) {
			live[c.ID] = struct{}{}
		}
	}
	liveLinks := map[string][]string{}
	var linked []string
	for _, l := range links {
		if _, ok := live[l.ClaimID]; !ok {
			continue
		}
		liveLinks[l.ClaimID] = append(liveLinks[l.ClaimID], l.EventID)
		linked = append(linked, l.EventID)
	}
	linked = sortedUnique(linked)
	stored, err := storedEvents(ctx, r.Events, linked)
	if err != nil {
		return Report{}, err
	}
	retracted, err := retractedEvents(ctx, r.Journal, stored)
	if err != nil {
		return Report{}, err
	}
	var unlinked []string
	for id := range live {
		if len(liveLinks[id]) == 0 {
			unlinked = append(unlinked, id)
		}
	}
	sort.Strings(unlinked)
	closed, err := closedLinks(ctx, r.Claims, unlinked)
	if err != nil {
		return Report{}, err
	}

	var rep Report
	ids := make([]string, 0, len(live))
	for id := range live {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		e := Classify(Facts{
			ClaimID: id, LiveEventIDs: liveLinks[id],
			Stored:    func(ev string) bool { _, ok := stored[ev]; return ok },
			Retracted: func(ev string) bool { return retracted[ev] },
			Closed:    closed[id],
		})
		rep.Totals.add(e)
		if !e.AnswerEligible {
			rep.Entries = append(rep.Entries, e)
		}
	}
	sort.SliceStable(rep.Entries, func(i, j int) bool {
		if rep.Entries[i].Class != rep.Entries[j].Class {
			return rep.Entries[i].Class < rep.Entries[j].Class
		}
		return rep.Entries[i].ClaimID < rep.Entries[j].ClaimID
	})
	return rep, nil
}

func (t *Totals) add(e Entry) {
	t.Live++
	switch e.Class {
	case ClassSupported:
		t.Supported++
	case ClassMissingLink:
		t.MissingLink++
	case ClassMissingSource:
		t.MissingSource++
	case ClassUnsupported:
		t.Unsupported++
	}
	if !e.AnswerEligible {
		t.Ineligible++
	}
	t.DanglingLinks += len(e.MissingEventIDs)
	t.RetractedLinks += len(e.RetractedEventIDs)
	t.ClosedLinks += len(e.ClosedLinks)
}

// storedEvents returns the subset of ids that are stored, keyed by id.
func storedEvents(ctx context.Context, events ports.EventRepository, ids []string) (map[string]domain.Event, error) {
	out := make(map[string]domain.Event, len(ids))
	for start := 0; start < len(ids); start += idBatch {
		got, err := events.ListByIDs(ctx, ids[start:min(len(ids), start+idBatch)])
		if err != nil {
			return nil, fmt.Errorf("list linked sources: %w", err)
		}
		for _, e := range got {
			out[e.ID] = e
		}
	}
	return out, nil
}

// retractedEvents reports which stored events are retracted now. A backend
// without a journal records no retractions, so nothing is retracted.
func retractedEvents(ctx context.Context, journal ports.JournalRepository, stored map[string]domain.Event) (map[string]bool, error) {
	out := map[string]bool{}
	if journal == nil || len(stored) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(stored))
	for id := range stored {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	hist, err := retraction.LoadHistories(ctx, journal, ids)
	if err != nil {
		return nil, fmt.Errorf("read retraction state: %w", err)
	}
	for id, h := range hist {
		if h.RetractedAt(timeZero) {
			out[id] = true
		}
	}
	return out, nil
}

// closedLinks returns the closed evidence history of claimIDs, by claim.
func closedLinks(ctx context.Context, claims ports.ClaimRepository, claimIDs []string) (map[string][]domain.ClosedEvidence, error) {
	out := map[string][]domain.ClosedEvidence{}
	for start := 0; start < len(claimIDs); start += idBatch {
		got, err := claims.ListClosedEvidenceByClaimIDs(ctx, claimIDs[start:min(len(claimIDs), start+idBatch)])
		if err != nil {
			return nil, fmt.Errorf("list closed evidence: %w", err)
		}
		for _, c := range got {
			out[c.ClaimID] = append(out[c.ClaimID], c)
		}
	}
	return out, nil
}

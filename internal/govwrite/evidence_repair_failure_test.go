package govwrite_test

import (
	"context"
	"errors"
	"testing"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/integrity"
	"go.klarlabs.de/mnemos/internal/ports"
)

// The governed repair writes in three steps: the journal record, the link,
// the trust rescore (#610). A failure at any step must leave a state a retry
// completes, with exactly one audit record and fresh trust. Journaling last
// lost the record for good: a failed journal append left the belief linked,
// so the next run found it supported and skipped it.

var errInjected = errors.New("injected failure")

// failingClaims fails UpsertEvidence or the scoped trust rescore on demand.
type failingClaims struct {
	ports.ClaimRepository
	failLink, failRescore bool
}

func (f *failingClaims) UpsertEvidence(ctx context.Context, links []domain.ClaimEvidence) error {
	if f.failLink {
		return errInjected
	}
	return f.ClaimRepository.UpsertEvidence(ctx, links)
}

func (f *failingClaims) RecomputeTrustForClaims(ctx context.Context, ids []string, scoring domain.TrustScoring) (int, error) {
	if f.failRescore {
		return 0, errInjected
	}
	return f.ClaimRepository.(ports.ScopedTrustScorer).RecomputeTrustForClaims(ctx, ids, scoring)
}

// failingJournal fails Append on demand and otherwise forwards, including the
// batched subject listing retraction state is read through.
type failingJournal struct {
	ports.JournalRepository
	failAppend bool
}

func (f *failingJournal) Append(ctx context.Context, entries []domain.JournalEntry) error {
	if f.failAppend {
		return errInjected
	}
	return f.JournalRepository.Append(ctx, entries)
}

func (f *failingJournal) ListBySubjects(ctx context.Context, subjectIDs, kinds []string) ([]domain.JournalEntry, error) {
	return f.JournalRepository.(ports.JournalSubjectsLister).ListBySubjects(ctx, subjectIDs, kinds)
}

func TestEvidenceRepair_EveryFailurePointConvergesOnRetryWithOneRecord(t *testing.T) {
	proposal := integrity.Proposal{ClaimID: "cl_repairable", EventID: "ev_b", SourceDocument: "/docs/b.md", Basis: integrity.Basis}
	note := domain.ChangeNote{Reason: "verified repair", ChangedBy: "tester"}

	for _, tc := range []struct {
		name string
		fail func(*failingClaims, *failingJournal)
		// afterFailure is the state the failed run must leave.
		linked, journaled bool
		// retryLinks is whether the retry writes the link itself, or finds it
		// written and only rescores.
		retryLinks bool
	}{
		{"journal append fails", func(_ *failingClaims, j *failingJournal) { j.failAppend = true }, false, false, true},
		{"link fails", func(c *failingClaims, _ *failingJournal) { c.failLink = true }, false, true, true},
		{"rescore fails", func(c *failingClaims, _ *failingJournal) { c.failRescore = true }, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w, conn := integrityBrain(t)
			claims := &failingClaims{ClaimRepository: conn.Claims}
			journal := &failingJournal{JournalRepository: conn.Journal}
			conn.Claims, conn.Journal = claims, journal
			tc.fail(claims, journal)

			if _, err := w.RepairEvidence(ctx, []integrity.Proposal{proposal}, note); !errors.Is(err, errInjected) {
				t.Fatalf("repair error = %v, want the injected failure", err)
			}
			if got := isLinked(t, conn.Claims, "cl_repairable", "ev_b"); got != tc.linked {
				t.Fatalf("after the failure linked = %v, want %v", got, tc.linked)
			}
			if got := len(repairRows(t, conn.Journal)); got != b2i(tc.journaled) {
				t.Fatalf("after the failure journal rows = %d, want %d", got, b2i(tc.journaled))
			}
			if beliefTrust(t, conn.Claims, "cl_repairable") != 0 {
				t.Fatal("trust was rescored although the repair failed before or at rescoring")
			}
			// The CLI finds what the failed run left unfinished from the record.
			pending, err := integrity.PendingRescores(ctx, repos(conn))
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != b2i(tc.journaled) {
				t.Fatalf("pending rescores = %+v, want %d", pending, b2i(tc.journaled))
			}

			*claims = failingClaims{ClaimRepository: claims.ClaimRepository}
			*journal = failingJournal{JournalRepository: journal.JournalRepository}
			res, err := w.RepairEvidence(ctx, []integrity.Proposal{proposal}, note)
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if tc.retryLinks && (len(res.Linked) != 1 || len(res.Rescored) != 0) {
				t.Fatalf("retry = %+v, want the link written", res)
			}
			if !tc.retryLinks && (len(res.Linked) != 0 || len(res.Rescored) != 1) {
				t.Fatalf("retry = %+v, want the earlier link rescored", res)
			}
			if len(res.Skipped) != 0 {
				t.Fatalf("retry skipped %+v", res.Skipped)
			}
			if !isLinked(t, conn.Claims, "cl_repairable", "ev_b") {
				t.Fatal("retry left the belief unlinked")
			}
			if rows := repairRows(t, conn.Journal); len(rows) != 1 {
				t.Fatalf("journal rows after retry = %d, want exactly one audit record", len(rows))
			}
			if beliefTrust(t, conn.Claims, "cl_repairable") <= 0 {
				t.Fatal("trust is stale after the retry")
			}
			if pending, err := integrity.PendingRescores(ctx, repos(conn)); err != nil || len(pending) != 0 {
				t.Fatalf("pending rescores after the retry = %+v, %v; want none", pending, err)
			}
		})
	}
}

func TestEvidenceRepair_DuplicateProposalsLinkOnce(t *testing.T) {
	ctx := context.Background()
	w, conn := integrityBrain(t)
	p := integrity.Proposal{ClaimID: "cl_repairable", EventID: "ev_b", SourceDocument: "/docs/b.md", Basis: integrity.Basis}

	rc, err := integrity.Recheck(ctx, repos(conn), []integrity.Proposal{p, p})
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Apply) != 1 || len(rc.Skipped) != 0 || len(rc.Repaired) != 0 {
		t.Fatalf("recheck of a duplicated proposal = %+v, want one", rc)
	}
	res, err := w.RepairEvidence(ctx, []integrity.Proposal{p, p}, domain.ChangeNote{ChangedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Linked) != 1 || len(res.Skipped) != 0 || len(res.Rescored) != 0 {
		t.Fatalf("repair of a duplicated proposal = %+v, want one link", res)
	}
}

func isLinked(t *testing.T, claims ports.ClaimRepository, claimID, eventID string) bool {
	t.Helper()
	links, err := claims.ListEvidenceByClaimIDs(context.Background(), []string{claimID})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range links {
		if l.EventID == eventID {
			return true
		}
	}
	return false
}

func repairRows(t *testing.T, journal ports.JournalRepository) []domain.JournalEntry {
	t.Helper()
	rows, err := journal.ListBySubject(context.Background(), "cl_repairable", 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.JournalEntry
	for _, r := range rows {
		if r.Kind == integrity.JournalKindEvidenceRepair {
			out = append(out, r)
		}
	}
	return out
}

func beliefTrust(t *testing.T, claims ports.ClaimRepository, id string) float64 {
	t.Helper()
	got, err := claims.ListByIDs(context.Background(), []string{id})
	if err != nil || len(got) != 1 {
		t.Fatalf("load %s: %v, %d", id, err, len(got))
	}
	return got[0].TrustScore
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

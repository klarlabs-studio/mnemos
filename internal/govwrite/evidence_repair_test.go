package govwrite_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	"go.klarlabs.de/mnemos/internal/integrity"
	"go.klarlabs.de/mnemos/internal/store"
)

// integrityBrain seeds a synthetic SQLite brain with every integrity outcome
// side by side (#610). Orphans cannot be made through the governed write path
// (a belief requires evidence), so the corrupt rows are written straight to
// the repositories, as a legacy write or a lost source would have left them.
//
//	cl_backed        independently source-backed control: linked to a stored episode
//	cl_repairable    no link; records /docs/b.md, whose one earlier episode states it
//	cl_no_record     no link and no recorded source
//	cl_paraphrase    no link; its recorded source does not state it verbatim
//	cl_ambiguous     no link; two episodes of its recorded source state it
//	cl_later         no link; the only episode stating it was ingested after it
//	cl_missing_src   linked to an episode that is not stored
//	cl_closed        its only link was closed (a withdrawn source)
//	cl_deprecated    no link, but deprecated: history, outside the live population
func integrityBrain(t *testing.T) (*govwrite.Writer, *store.Conn) {
	t.Helper()
	ctx := context.Background()
	w, conn := newSQLiteWriter(t)
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	src := func(path string) map[string]string {
		return map[string]string{"input_source": "file", "input_source_path": path}
	}
	events := []domain.Event{
		{ID: "ev_a", Content: "The ledger service retries payments three times.", Metadata: src("/docs/a.md"), Timestamp: t0, IngestedAt: t0},
		{ID: "ev_b", Content: "Notes. The billing queue drains every five minutes. End.", Metadata: src("/docs/b.md"), Timestamp: t0, IngestedAt: t0},
		{ID: "ev_c1", Content: "The audit log is append only.", Metadata: src("/docs/c.md"), Timestamp: t0, IngestedAt: t0},
		{ID: "ev_c2", Content: "The audit log is append only. Reviewed again.", Metadata: src("/docs/c.md"), Timestamp: t0, IngestedAt: t0},
		{ID: "ev_d", Content: "Invoices are archived after ninety days.", Metadata: src("/docs/d.md"), Timestamp: t0, IngestedAt: t0.Add(48 * time.Hour)},
		{ID: "ev_e", Content: "The export job runs nightly.", Metadata: src("/docs/e.md"), Timestamp: t0, IngestedAt: t0},
	}
	for _, e := range events {
		e.SourceInputID = "in_" + e.ID
		e.CreatedBy = "tester"
		if err := conn.Events.Append(ctx, e); err != nil {
			t.Fatalf("seed %s: %v", e.ID, err)
		}
	}
	at := t0.Add(time.Hour)
	claim := func(id, text, doc string) domain.Claim {
		return domain.Claim{ID: id, Text: text, Type: domain.ClaimTypeFact, Confidence: 0.8,
			Status: domain.ClaimStatusActive, CreatedAt: at, ValidFrom: at, CreatedBy: "tester", SourceDocument: doc}
	}
	deprecated := claim("cl_deprecated", "A retired belief", "")
	deprecated.Status = domain.ClaimStatusDeprecated
	claims := []domain.Claim{
		claim("cl_backed", "The ledger service retries payments three times", "/docs/a.md"),
		claim("cl_repairable", "The billing queue drains every five minutes", "/docs/b.md"),
		claim("cl_no_record", "Something nobody recorded the source of", ""),
		claim("cl_paraphrase", "Billing drains its queue each five minutes", "/docs/b.md"),
		claim("cl_ambiguous", "The audit log is append only", "/docs/c.md"),
		claim("cl_later", "Invoices are archived after ninety days", "/docs/d.md"),
		claim("cl_missing_src", "The cache warms on boot", ""),
		claim("cl_closed", "The export job runs nightly", "/docs/e.md"),
		deprecated,
	}
	if err := conn.Claims.Upsert(ctx, claims); err != nil {
		t.Fatalf("seed claims: %v", err)
	}
	if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{
		{ClaimID: "cl_backed", EventID: "ev_a"},
		{ClaimID: "cl_missing_src", EventID: "ev_gone"},
		{ClaimID: "cl_closed", EventID: "ev_e"},
	}); err != nil {
		t.Fatalf("seed evidence: %v", err)
	}
	if err := conn.Claims.CloseEvidence(ctx, "cl_closed", "ev_e", at.Add(time.Hour),
		domain.ChangeNote{Reason: "source withdrawn", ChangedBy: "tester"}); err != nil {
		t.Fatalf("close evidence: %v", err)
	}
	return w, conn
}

func repos(conn *store.Conn) integrity.Repos {
	return integrity.Repos{Claims: conn.Claims, Events: conn.Events, Journal: conn.Journal}
}

func entriesByID(rep integrity.Report) map[string]integrity.Entry {
	out := map[string]integrity.Entry{}
	for _, e := range rep.Entries {
		out[e.ClaimID] = e
	}
	return out
}

func TestIntegrityInventory_SeparatesCausesAndKeepsHealthyEvidenceEligible(t *testing.T) {
	ctx := context.Background()
	_, conn := integrityBrain(t)

	rep, err := integrity.Inventory(ctx, repos(conn))
	if err != nil {
		t.Fatal(err)
	}
	want := integrity.Totals{Live: 8, Supported: 1, MissingLink: 5, MissingSource: 1, Unsupported: 1,
		Ineligible: 7, DanglingLinks: 1, ClosedLinks: 1}
	if rep.Totals != want {
		t.Fatalf("totals = %+v, want %+v", rep.Totals, want)
	}
	got := entriesByID(rep)
	if _, listed := got["cl_backed"]; listed {
		t.Fatal("the source-backed control is listed as ineligible")
	}
	if _, listed := got["cl_deprecated"]; listed {
		t.Fatal("a deprecated belief is outside the live population")
	}
	for id, class := range map[string]integrity.Class{
		"cl_repairable": integrity.ClassMissingLink, "cl_no_record": integrity.ClassMissingLink,
		"cl_missing_src": integrity.ClassMissingSource, "cl_closed": integrity.ClassUnsupported,
	} {
		e := got[id]
		if e.Class != class || e.AnswerEligible || e.Explanation == "" {
			t.Errorf("%s = %+v, want class %s, ineligible, explained", id, e, class)
		}
	}
	if e := got["cl_missing_src"]; len(e.MissingEventIDs) != 1 || e.MissingEventIDs[0] != "ev_gone" {
		t.Errorf("missing source not named: %+v", e)
	}
	if e := got["cl_closed"]; len(e.ClosedLinks) != 1 || e.ClosedLinks[0].Reason != "source withdrawn" {
		t.Errorf("closed history not reported: %+v", e)
	}
}

func TestEvidenceRepair_LinksOnlyVerifiedOriginalSourcesIdempotentlyAndAudited(t *testing.T) {
	ctx := context.Background()
	w, conn := integrityBrain(t)
	before, err := conn.Claims.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}

	rep, err := integrity.Inventory(ctx, repos(conn))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := integrity.PlanRepair(ctx, repos(conn), rep)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Proposals) != 1 || plan.Proposals[0].ClaimID != "cl_repairable" || plan.Proposals[0].EventID != "ev_b" {
		t.Fatalf("proposals = %+v, want only cl_repairable -> ev_b", plan.Proposals)
	}
	unresolved := map[string]bool{}
	for _, u := range plan.Unresolved {
		if u.Reason == "" {
			t.Errorf("%s unresolved without a reason", u.ClaimID)
		}
		unresolved[u.ClaimID] = true
	}
	for _, id := range []string{"cl_no_record", "cl_paraphrase", "cl_ambiguous", "cl_later", "cl_missing_src", "cl_closed"} {
		if !unresolved[id] {
			t.Errorf("%s was neither proposed nor reported unresolved", id)
		}
	}

	// The plan is a preview: computing it wrote nothing.
	if again, _ := integrity.Inventory(ctx, repos(conn)); again.Totals != rep.Totals {
		t.Fatalf("planning changed the store: %+v -> %+v", rep.Totals, again.Totals)
	}

	note := domain.ChangeNote{Reason: "verified repair", ChangedBy: "tester"}
	res, err := w.RepairEvidence(ctx, plan.Proposals, note)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Linked) != 1 || len(res.Skipped) != 0 {
		t.Fatalf("first repair = %+v, want one link", res)
	}

	after, err := integrity.Inventory(ctx, repos(conn))
	if err != nil {
		t.Fatal(err)
	}
	if after.Totals.Supported != 2 || after.Totals.MissingLink != 4 || after.Totals.MissingSource != 1 || after.Totals.Unsupported != 1 {
		t.Fatalf("after repair totals = %+v", after.Totals)
	}
	if _, listed := entriesByID(after)["cl_repairable"]; listed {
		t.Fatal("the repaired belief is still ineligible")
	}

	// Audited: one journal row naming the source, basis and actor, and one
	// completion row saying its rescore finished (#617).
	all, err := conn.Journal.ListBySubject(ctx, "cl_repairable", 10)
	if err != nil {
		t.Fatal(err)
	}
	var rows, done []domain.JournalEntry
	for _, row := range all {
		switch row.Kind {
		case integrity.JournalKindEvidenceRepair:
			rows = append(rows, row)
		case integrity.JournalKindEvidenceRescored:
			done = append(done, row)
		}
	}
	if len(rows) != 1 || len(done) != 1 || len(all) != 2 {
		t.Fatalf("journal = %+v, want one evidence_repair row and one evidence_repair_rescored row", all)
	}
	var rec integrity.RepairRecord
	if err := json.Unmarshal([]byte(rows[0].Data), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.EventID != "ev_b" || rec.Basis != integrity.Basis || rec.RepairedBy != "tester" || rec.Reason != "verified repair" {
		t.Fatalf("repair record = %+v", rec)
	}

	// Idempotent: the same request again links nothing and records nothing;
	// it only rescores the belief its own earlier repair linked.
	res, err = w.RepairEvidence(ctx, plan.Proposals, note)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Linked) != 0 || len(res.Skipped) != 0 || len(res.Rescored) != 1 {
		t.Fatalf("repeat repair = %+v, want nothing linked and the earlier repair rescored", res)
	}
	if rows, _ := conn.Journal.ListBySubject(ctx, "cl_repairable", 10); len(rows) != 2 {
		t.Fatalf("repeat repair journaled again: %d rows, want the same repair and completion rows", len(rows))
	}

	// A guessed link is refused at write time, whatever the caller sends.
	res, err = w.RepairEvidence(ctx, []integrity.Proposal{{ClaimID: "cl_ambiguous", EventID: "ev_c1"}, {ClaimID: "cl_missing_src", EventID: "ev_a"}}, note)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Linked) != 0 || len(res.Skipped) != 2 {
		t.Fatalf("unverified links were written: %+v", res)
	}
	for _, s := range res.Skipped {
		if want := map[string]integrity.Class{"cl_ambiguous": integrity.ClassMissingLink, "cl_missing_src": integrity.ClassMissingSource}[s.ClaimID]; s.Class != want {
			t.Errorf("%s skipped as %s, want %s", s.ClaimID, s.Class, want)
		}
	}

	// History is kept: no belief deleted, the closed link still recorded.
	now, err := conn.Claims.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(now) != len(before) {
		t.Fatalf("beliefs %d -> %d: a repair must never delete", len(before), len(now))
	}
	closed, err := conn.Claims.ListClosedEvidenceByClaimIDs(ctx, []string{"cl_closed"})
	if err != nil || len(closed) != 1 {
		t.Fatalf("closed history = %v, %v", closed, err)
	}
}

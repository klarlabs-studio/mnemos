package govwrite_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/integrity"
	"go.klarlabs.de/mnemos/internal/ports"
	"go.klarlabs.de/mnemos/internal/store"
	"go.klarlabs.de/mnemos/internal/trust"
)

// Follow-ups from the #616 review (#617). Synthetic stores only.

var t617 = time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)

func seedFollowupEvent(t *testing.T, conn *store.Conn, id, content, path string, ingested time.Time) {
	t.Helper()
	e := domain.Event{ID: id, Content: content, Timestamp: ingested, IngestedAt: ingested, SourceInputID: "in_" + id, CreatedBy: "tester",
		Metadata: map[string]string{"input_source": "file", "input_source_path": path}}
	if err := conn.Events.Append(context.Background(), e); err != nil {
		t.Fatalf("seed %s: %v", id, err)
	}
}

func seedFollowupClaim(t *testing.T, conn *store.Conn, id, text, doc string) {
	t.Helper()
	at := t617.Add(time.Hour)
	if err := conn.Claims.Upsert(context.Background(), []domain.Claim{{ID: id, Text: text, Type: domain.ClaimTypeFact, Confidence: 0.8,
		Status: domain.ClaimStatusActive, CreatedAt: at, ValidFrom: at, CreatedBy: "tester", SourceDocument: doc}}); err != nil {
		t.Fatalf("seed claim %s: %v", id, err)
	}
}

// (a) A belief that has live links and closed ones is reported with its
// closed history, and Totals.ClosedLinks counts every closed link.
func TestIntegrityInventory_ReadsClosedLinksOfLinkedBeliefs(t *testing.T) {
	ctx := context.Background()
	_, conn := newSQLiteWriter(t)
	seedFollowupEvent(t, conn, "ev_live", "The relay restarts nightly.", "/docs/r.md", t617)
	seedFollowupEvent(t, conn, "ev_old", "The relay restarts nightly. Old copy.", "/docs/r.md", t617)
	seedFollowupClaim(t, conn, "cl_supported_closed", "The relay restarts nightly", "/docs/r.md")
	seedFollowupClaim(t, conn, "cl_missing_closed", "The proxy drains connections", "")
	if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{
		{ClaimID: "cl_supported_closed", EventID: "ev_live"},
		{ClaimID: "cl_supported_closed", EventID: "ev_old"},
		{ClaimID: "cl_missing_closed", EventID: "ev_gone"},
		{ClaimID: "cl_missing_closed", EventID: "ev_old"},
	}); err != nil {
		t.Fatal(err)
	}
	note := domain.ChangeNote{Reason: "merge closed a link", ChangedBy: "tester"}
	for _, c := range []string{"cl_supported_closed", "cl_missing_closed"} {
		if err := conn.Claims.CloseEvidence(ctx, c, "ev_old", t617.Add(2*time.Hour), note); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := integrity.Inventory(ctx, repos(conn))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Totals.ClosedLinks != 2 {
		t.Errorf("Totals.ClosedLinks = %d, want 2 (one per belief, both with live links)", rep.Totals.ClosedLinks)
	}
	e, ok := entriesByID(rep)["cl_missing_closed"]
	if !ok || e.Class != integrity.ClassMissingSource {
		t.Fatalf("cl_missing_closed entry = %+v, want missing_source", e)
	}
	if len(e.ClosedLinks) != 1 {
		t.Errorf("cl_missing_closed closed links = %v, want its one closed link", e.ClosedLinks)
	}
}

// (c) Two links whose ids would collide in the colon-joined form each get
// their own journal record.
func TestEvidenceRepair_RecordIDsDoNotCollideOnColons(t *testing.T) {
	if integrity.RepairJournalID("q:a", "x") == integrity.RepairJournalID("q", "a:x") {
		t.Fatal(`RepairJournalID("q:a","x") == RepairJournalID("q","a:x")`)
	}
	ctx := context.Background()
	w, conn := newSQLiteWriter(t)
	seedFollowupEvent(t, conn, "x", "The alpha pump runs hourly.", "/docs/x.md", t617)
	seedFollowupEvent(t, conn, "a:x", "The beta pump runs daily.", "/docs/ax.md", t617)
	seedFollowupClaim(t, conn, "q:a", "The alpha pump runs hourly", "/docs/x.md")
	seedFollowupClaim(t, conn, "q", "The beta pump runs daily", "/docs/ax.md")
	rep, err := integrity.Inventory(ctx, repos(conn))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := integrity.PlanRepair(ctx, repos(conn), rep)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Proposals) != 2 {
		t.Fatalf("proposals = %+v, want both beliefs", plan)
	}
	if _, err := w.RepairEvidence(ctx, plan.Proposals, domain.ChangeNote{Reason: "repair", ChangedBy: "tester"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]string{{"q:a", "x"}, {"q", "a:x"}} {
		rows, err := conn.Journal.ListBySubject(ctx, p[0], 10)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range rows {
			var rec integrity.RepairRecord
			if row.Kind == integrity.JournalKindEvidenceRepair && json.Unmarshal([]byte(row.Data), &rec) == nil && rec.ClaimID == p[0] && rec.EventID == p[1] {
				found = true
			}
		}
		if !found {
			t.Errorf("no repair record of its own for %s → %s", p[0], p[1])
		}
	}
}

// (d) The recorded source is looked up as stored: a path with surrounding
// whitespace finds the episodes recorded under that same string.
func TestPlanRepair_LooksUpTheSourceAsStored(t *testing.T) {
	ctx := context.Background()
	_, conn := newSQLiteWriter(t)
	seedFollowupEvent(t, conn, "ev_ws", "The mirror syncs at noon.", " /docs/w.md ", t617)
	seedFollowupEvent(t, conn, "ev_trimmed", "The mirror syncs at noon.", "/docs/w.md", t617)
	seedFollowupClaim(t, conn, "cl_ws", "The mirror syncs at noon", " /docs/w.md ")
	rep, err := integrity.Inventory(ctx, repos(conn))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := integrity.PlanRepair(ctx, repos(conn), rep)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Proposals) != 1 || plan.Proposals[0].EventID != "ev_ws" {
		t.Fatalf("plan = %+v, want the one episode recorded under the same string, ev_ws", plan)
	}
}

// (e) Pending rescores are found by a completion record, not by comparing
// timestamps, and past any single read's cap.
func TestPendingRescores_CompletionRecordsAndPaging(t *testing.T) {
	ctx := context.Background()
	w, conn := newSQLiteWriter(t)
	seedFollowupEvent(t, conn, "ev_p", "The poller wakes every minute.", "/docs/p.md", t617)
	seedFollowupClaim(t, conn, "cl_p", "The poller wakes every minute", "/docs/p.md")
	rep, err := integrity.Inventory(ctx, repos(conn))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := integrity.PlanRepair(ctx, repos(conn), rep)
	if err != nil || len(plan.Proposals) != 1 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if _, err := w.RepairEvidence(ctx, plan.Proposals, domain.ChangeNote{Reason: "repair", ChangedBy: "tester"}); err != nil {
		t.Fatal(err)
	}
	if got, err := integrity.PendingRescores(ctx, repos(conn)); err != nil || len(got) != 0 {
		t.Fatalf("after a completed repair: pending = %+v, %v; want none", got, err)
	}

	// Repairs that recorded their link and failed before the rescore: the
	// belief was rescored in the same second just before, which the
	// timestamp comparison could not see.
	now := time.Now().UTC().Truncate(time.Second).Add(500 * time.Millisecond)
	var want []string
	for i := 0; i < 5; i++ {
		id := "cl_f" + string(rune('a'+i))
		seedFollowupClaim(t, conn, id, "Failed repair belief "+id, "")
		if _, err := conn.Claims.(ports.ScopedTrustScorer).RecomputeTrustForClaims(ctx, []string{id}, trust.Scorer(now.Add(-200*time.Millisecond))); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(integrity.RepairRecord{ClaimID: id, EventID: "ev_p", SourceDocument: "/docs/p.md", Basis: "test",
			RepairedAt: now, RepairedBy: "tester", RescoreMarked: true})
		if err := conn.Journal.Append(ctx, []domain.JournalEntry{{ID: integrity.RepairJournalID(id, "ev_p"), At: now,
			Kind: integrity.JournalKindEvidenceRepair, SubjectID: id, Data: string(data)}}); err != nil {
			t.Fatal(err)
		}
		want = append(want, id)
	}
	restore := integrity.SetRepairRecordPageForTest(2)
	defer restore()
	got, err := integrity.PendingRescores(ctx, repos(conn))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range got {
		ids = append(ids, p.ClaimID)
	}
	if len(ids) != len(want) {
		t.Fatalf("pending = %v, want %v (read in pages of 2)", ids, want)
	}
}

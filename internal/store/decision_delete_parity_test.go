package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

// Deleting a decision leaves neither its text nor its id anywhere in the
// database, on every backend. What it was linked to and what other decisions
// say stays.
func TestDeleteDecision_AcrossBackends(t *testing.T) {
	ctx := context.Background()
	const id, other, text = "dc-remove-me", "dc-stay", "hunter2-was-the-password"
	for _, b := range decisionBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			conn, now := b.conn, time.Now().UTC().Truncate(time.Second)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			agent := domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", Session: "s-1", ForUser: "usr_1"}
			must(conn.Claims.Upsert(ctx, []domain.Claim{{ID: "cl-1", Text: "the database is small", Type: domain.ClaimTypeFact,
				Confidence: 0.5, Status: domain.ClaimStatusActive, CreatedAt: now}}))
			for _, decision := range []string{id, other} {
				d := domain.Decision{ID: decision, Statement: text, Reasoning: text, Alternatives: []string{text}, RiskLevel: domain.RiskLevelLow, Beliefs: []string{"cl-1"}, ChosenAt: now}
				if decision == other {
					d.Statement, d.Reasoning, d.Alternatives = "stays", "", nil
				}
				must(conn.Decisions.Append(ctx, d, agent))
				d.Statement += " (corrected)"
				must(conn.Decisions.Append(ctx, d, agent))
				must(conn.Embeddings.Upsert(ctx, decision, domain.RelEntityDecision, []float32{1, 0}, "test", ""))
				must(conn.EntityRels.Upsert(ctx, []domain.EntityRelationship{
					{ID: "er-from-" + decision, Kind: domain.RelationshipTypeValidates, FromID: decision, FromType: domain.RelEntityDecision, ToID: "cl-1", ToType: "claim", CreatedAt: now},
					{ID: "er-to-" + decision, Kind: domain.RelationshipTypeCauses, FromID: "ac-1", FromType: "action", ToID: decision, ToType: domain.RelEntityDecision, CreatedAt: now},
				}))
				if conn.Expectations != nil {
					must(conn.Expectations.Upsert(ctx, domain.Expectation{ClaimID: domain.DecisionExpectationKey(decision), Predicted: 3, CreatedAt: now}))
				}
			}
			if conn.Incidents != nil {
				must(conn.Incidents.Upsert(ctx, domain.Incident{ID: "in-1", Title: "outage", Severity: domain.IncidentSeverityLow,
					Status: domain.IncidentStatusOpen, OpenedAt: now, DecisionIDs: []string{"dc-first", id, other}}))
				must(conn.Incidents.Upsert(ctx, domain.Incident{ID: "in-2", Title: "only this", Severity: domain.IncidentSeverityLow,
					Status: domain.IncidentStatusOpen, OpenedAt: now, DecisionIDs: []string{id}}))
			}
			if len(whereStored(t, conn, b.name, id)) == 0 && b.name != "memory" {
				t.Fatal("the search finds nothing before the deletion either")
			}

			must(conn.Decisions.Delete(ctx, id, agent))

			for _, word := range []string{id, text} {
				if left := whereStored(t, conn, b.name, word); len(left) > 0 {
					t.Errorf("%q is still in %v", word, left)
				}
			}
			for name, err := range map[string]error{
				"GetByID":       second(conn.Decisions.GetByID(ctx, id)),
				"ListVersions":  second(conn.Decisions.ListVersions(ctx, id)),
				"a second time": conn.Decisions.Delete(ctx, id, agent),
			} {
				if !errors.Is(err, domain.ErrDecisionNotFound) {
					t.Errorf("%s after the deletion: %v", name, err)
				}
			}
			// The rest is untouched.
			if got := versionsOf(t, conn, other); len(got) != 2 {
				t.Errorf("the other decision has %d versions, want 2", len(got))
			}
			if beliefs, err := conn.Decisions.ListBeliefs(ctx, other); err != nil || !reflect.DeepEqual(beliefs, []string{"cl-1"}) {
				t.Errorf("the other decision rests on %v, %v", beliefs, err)
			}
			if edges, err := conn.EntityRels.ListByEntity(ctx, other, domain.RelEntityDecision); err != nil || len(edges) != 2 {
				t.Errorf("the other decision has %d associations, %v; want 2", len(edges), err)
			}
			if edges, err := conn.EntityRels.ListByEntity(ctx, id, domain.RelEntityDecision); err != nil || len(edges) != 0 {
				t.Errorf("the deleted decision has %d associations, %v", len(edges), err)
			}
			if vectors, err := conn.Embeddings.ListByEntityType(ctx, domain.RelEntityDecision); err != nil || len(vectors) != 1 {
				t.Errorf("%d search vectors, %v; want the other decision's", len(vectors), err)
			}
			if claims, err := conn.Claims.ListByIDs(ctx, []string{"cl-1"}); err != nil || len(claims) != 1 {
				t.Errorf("the belief is gone: %v, %v", claims, err)
			}
			if conn.Expectations != nil {
				if _, ok, err := conn.Expectations.Get(ctx, domain.DecisionExpectationKey(id)); ok || err != nil {
					t.Errorf("the expected outcome is still there: %v, %v", ok, err)
				}
				if _, ok, err := conn.Expectations.Get(ctx, domain.DecisionExpectationKey(other)); !ok || err != nil {
					t.Errorf("the other expected outcome: %v, %v", ok, err)
				}
			}
			if conn.Incidents != nil {
				for incident, want := range map[string][]string{"in-1": {"dc-first", other}, "in-2": {}} {
					got, ok, err := conn.Incidents.GetByID(ctx, incident)
					if err != nil || !ok || len(got.DecisionIDs) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got.DecisionIDs, want)) {
						t.Errorf("incident %s names %v, %v; want %v", incident, got.DecisionIDs, err, want)
					}
				}
			}
			deletions, err := conn.Decisions.ListDeletions(ctx)
			if err != nil || len(deletions) != 1 || deletions[0].By != agent || time.Since(deletions[0].At).Abs() > time.Hour {
				t.Errorf("deletions: %+v, %v", deletions, err)
			}
		})
	}
}

func second[T any](_ T, err error) error { return err }

// whereStored returns every "table.column" of the backend's database that holds
// word. The tables come from the database itself, so a new one is searched too.
func whereStored(t *testing.T, conn *store.Conn, backend, word string) []string {
	t.Helper()
	db, ok := conn.Raw.(*sql.DB)
	if !ok {
		return nil // in memory there is nothing to search
	}
	list, column, quote := "", "CAST(%s AS CHAR)", "`"
	switch backend {
	case "sqlite", "libsql":
		list = `SELECT m.name, p.name FROM sqlite_master m JOIN pragma_table_info(m.name) p WHERE m.type = 'table' AND m.sql NOT LIKE 'CREATE VIRTUAL%' AND m.name NOT LIKE '%_fts_%'`
		column, quote = "CAST(%s AS TEXT)", `"`
	case "postgres":
		list = `SELECT c.table_name, c.column_name FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name) WHERE table_schema = current_schema() AND t.table_type = 'BASE TABLE'`
		column, quote = "%s::text", `"`
	case "mysql":
		list = `SELECT c.TABLE_NAME, c.COLUMN_NAME FROM information_schema.columns c JOIN information_schema.tables t ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME WHERE c.TABLE_SCHEMA = DATABASE() AND t.TABLE_TYPE = 'BASE TABLE'`
	default:
		t.Fatalf("no search for backend %q", backend)
	}
	rows, err := db.QueryContext(context.Background(), list)
	if err != nil {
		t.Fatal(err)
	}
	var columns [][2]string
	for rows.Next() {
		var c [2]string
		if err := rows.Scan(&c[0], &c[1]); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	if len(columns) < 50 {
		t.Fatalf("only %d columns found, the search looks in the wrong place", len(columns))
	}
	var out []string
	for _, c := range columns {
		name := quote + c[1] + quote
		var n int
		query := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s LIKE '%%%s%%'", quote+c[0]+quote, fmt.Sprintf(column, name), word)
		if err := db.QueryRowContext(context.Background(), query).Scan(&n); err != nil { //nolint:gosec // names come from the database, the word from this test
			t.Fatalf("search %s: %v", strings.Join(c[:], "."), err)
		}
		if n > 0 {
			out = append(out, strings.Join(c[:], "."))
		}
	}
	return out
}

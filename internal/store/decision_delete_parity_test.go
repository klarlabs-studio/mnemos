package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	const id, other, text = "dc-remove-me", "dc-stay", "a-sentence-to-be-deleted"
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
				ref := domain.Reference{Kind: domain.ReferenceTask, Ref: "private/project#7"}
				must(conn.DecisionRefs.Add(ctx, decision, []domain.Reference{ref, {Kind: domain.ReferenceADR, Ref: "private/project:" + decision + ".md"}}, domain.ReferenceGiven, agent))
				must(conn.DecisionRefs.Remove(ctx, decision, ref, agent))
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

			if _, err := conn.Decisions.Delete(ctx, id, agent); err != nil {
				t.Fatal(err)
			}

			for _, word := range []string{id, text} {
				if left := whereStored(t, conn, b.name, word); len(left) > 0 {
					t.Errorf("%q is still in %v", word, left)
				}
			}
			for name, err := range map[string]error{
				"GetByID":       second(conn.Decisions.GetByID(ctx, id)),
				"ListVersions":  second(conn.Decisions.ListVersions(ctx, id)),
				"a second time": second(conn.Decisions.Delete(ctx, id, agent)),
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

// The text is gone from the files too, not only from the tables. It was recorded
// again before, long and short, among other decisions that make rows move.
func TestDeleteDecision_LeavesNoTextInTheFiles(t *testing.T) {
	ctx := context.Background()
	const phrase = "a-sentence-to-be-deleted"
	for _, scheme := range []string{"sqlite", "libsql"} {
		for _, repeats := range []int{1, 8, 60, 600} {
			t.Run(fmt.Sprintf("%s, %d times the text", scheme, repeats), func(t *testing.T) {
				file := filepath.Join(t.TempDir(), "brain.db")
				conn, err := store.Open(ctx, scheme+"://"+file)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				record := func(id, text string) {
					t.Helper()
					if err := conn.Decisions.Append(ctx, domain.Decision{ID: id, Statement: text, Reasoning: text, Alternatives: []string{text},
						RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now()}, domain.WrittenBy{}); err != nil {
						t.Fatal(err)
					}
				}
				others := func(prefix string) {
					for i := range 60 {
						record(fmt.Sprintf("dc-%02d-%s", i, prefix), strings.Repeat("other ", 1+i*7%90))
					}
				}
				others("a")
				text := strings.Repeat(phrase+" ", repeats)
				record("dc-30-deleted", "first "+text)
				record("dc-30-deleted", "second "+text)
				record("dc-30-deleted", "corrected")
				ref := domain.Reference{Kind: domain.ReferenceADR, Ref: "o/r:" + phrase + ".md"}
				for range 3 { // moved about among the others, too
					if err := conn.DecisionRefs.Add(ctx, "dc-30-deleted", []domain.Reference{ref}, domain.ReferenceGiven, domain.WrittenBy{}); err != nil {
						t.Fatal(err)
					}
					if err := conn.DecisionRefs.Remove(ctx, "dc-30-deleted", ref, domain.WrittenBy{}); err != nil {
						t.Fatal(err)
					}
				}
				others("b")
				if inFiles(t, file, phrase) == 0 {
					t.Fatal("the text is not found before the deletion either")
				}
				left, err := conn.Decisions.Delete(ctx, "dc-30-deleted", domain.WrittenBy{})
				if err != nil || left != domain.DeletedTextGone {
					t.Fatalf("deleted, with the text left in %q, %v", left, err)
				}
				if n := inFiles(t, file, phrase); n != 0 {
					t.Errorf("the text is still in the files %d times", n)
				}
			})
		}
	}
}

// Somebody who reads meanwhile keeps the log from being emptied. The answer
// says so instead of promising too much.
func TestDeleteDecision_SaysWhenTheLogIsBusy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	file := filepath.Join(t.TempDir(), "brain.db")
	conn, err := store.Open(ctx, "sqlite://"+file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	seedDecisions(t, conn, "dc-1")
	reader, err := conn.Raw.(*sql.DB).BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback() }()
	var n int
	if err := reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM decisions").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if left, err := conn.Decisions.Delete(ctx, "dc-1", domain.WrittenBy{}); err != nil || left != domain.DeletedTextInLog {
		t.Errorf("the text is left in %q, %v; want the log named", left, err)
	}
}

func seedDecisions(t *testing.T, conn *store.Conn, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := conn.Decisions.Append(context.Background(), domain.Decision{ID: id, Statement: id, RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now()}, domain.WrittenBy{}); err != nil {
			t.Fatal(err)
		}
	}
}

// inFiles counts word in the database file and in its logs.
func inFiles(t *testing.T, file, word string) int {
	t.Helper()
	n := 0
	for _, suffix := range []string{"", "-wal", "-journal"} {
		raw, err := os.ReadFile(file + suffix) //nolint:gosec // the test's own file
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		n += bytes.Count(raw, []byte(word))
	}
	return n
}

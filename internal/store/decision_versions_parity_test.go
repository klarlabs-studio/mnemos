package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

func decisionBackends(t *testing.T) []backendConn {
	t.Helper()
	conn, err := store.Open(context.Background(), "libsql://"+filepath.Join(t.TempDir(), "versions.db"))
	if err != nil {
		t.Fatalf("open libsql: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return append(openBackends(t), backendConn{name: "libsql", conn: conn})
}

func versionsOf(t *testing.T, conn *store.Conn, id string) []domain.DecisionVersion {
	t.Helper()
	versions, err := conn.Decisions.ListVersions(context.Background(), id)
	if err != nil {
		t.Fatalf("list versions of %s: %v", id, err)
	}
	for i, v := range versions {
		if v.Version != i+1 || v.DecisionID != id {
			t.Fatalf("version %d of %s is numbered %d for %s", i+1, id, v.Version, v.DecisionID)
		}
	}
	current, err := conn.Decisions.GetByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !versions[len(versions)-1].State.SameContent(current) {
		t.Errorf("last version is not the current state:\n%+v\n%+v", versions[len(versions)-1].State, current)
	}
	return versions
}

func changesOf(versions []domain.DecisionVersion) []domain.DecisionChange {
	var out []domain.DecisionChange
	for _, v := range versions {
		out = append(out, v.Change)
	}
	return out
}

// A decision's life on every backend: recorded, revised, the same again,
// outcomes attached. Each change keeps the state after it, who made it and when.
func TestDecisionVersions_AcrossBackends(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	person := domain.WrittenBy{Kind: domain.WriterPerson, ID: "usr-1"}
	agent := domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", Session: "s-7", ForUser: "usr-1"}
	for _, b := range decisionBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			for _, id := range []string{"cl-v1", "cl-v2"} {
				if err := b.conn.Claims.Upsert(ctx, []domain.Claim{{ID: id, Text: id, Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive, Confidence: 0.5, CreatedAt: at}}); err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now().Add(-time.Second)
			first := domain.Decision{
				ID: "dc-v", Statement: "ship on friday", Plan: "p", Reasoning: "r", RiskLevel: domain.RiskLevelHigh,
				Beliefs: []string{"cl-v1"}, Alternatives: []string{"wait"}, OutcomeID: "oc-1",
				Scope: domain.Scope{Service: "checkout", Env: "production", Team: "payments"}, ChosenAt: at, CreatedBy: "usr-1",
				DecidedBy: domain.DecidedBy{Kind: domain.WriterPerson, Name: "Felix"},
			}
			// Without outcome and scope, which stay; with another belief, which is added.
			second := domain.Decision{ID: "dc-v", Statement: "ship on monday", RiskLevel: domain.RiskLevelLow, Beliefs: []string{"cl-v2"}, ChosenAt: at.Add(time.Hour), CreatedBy: "usr-2"}
			third := second
			third.Scope = domain.Scope{Service: "search"}
			third.DecidedBy = domain.DecidedBy{Kind: domain.WriterAgent, Name: "codex"}
			for _, step := range []struct {
				d  domain.Decision
				by domain.WrittenBy
			}{{first, person}, {second, agent}, {second, person}, {third, agent}, {third, agent}} {
				if err := b.conn.Decisions.Append(ctx, step.d, step.by); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := b.conn.Decisions.AttachOutcome(ctx, "dc-v", "oc-2", person); err != nil {
					t.Fatal(err)
				}
			}

			versions := versionsOf(t, b.conn, "dc-v")
			want := []domain.DecisionChange{domain.DecisionRecorded, domain.DecisionRevised, domain.DecisionRevised, domain.DecisionOutcomeAttached}
			if got := changesOf(versions); !reflect.DeepEqual(got, want) {
				t.Fatalf("changes %v, want %v", got, want)
			}
			if versions[0].By != person || versions[1].By != agent || versions[3].By != person {
				t.Errorf("authors: %+v", versions)
			}
			for _, v := range versions {
				if v.At.Before(started) || v.At.After(time.Now().Add(time.Second)) {
					t.Errorf("version %d at %v, want the time of writing", v.Version, v.At)
				}
			}
			if !versions[0].State.SameContent(first) {
				t.Errorf("first state: %+v", versions[0].State)
			}
			if s := versions[1].State; s.Statement != "ship on monday" || s.OutcomeID != "oc-1" || s.Scope != first.Scope || s.DecidedBy != first.DecidedBy {
				t.Errorf("empty outcome, scope or decided by was not kept: %+v", s)
			}

			got, err := b.conn.Decisions.GetByID(ctx, "dc-v")
			if err != nil {
				t.Fatal(err)
			}
			if got.OutcomeID != "oc-2" || got.Scope != third.Scope || got.DecidedBy != third.DecidedBy || !reflect.DeepEqual(got.Beliefs, []string{"cl-v1", "cl-v2"}) {
				t.Errorf("current state: %+v", got)
			}
			if !got.ChosenAt.Equal(at) || got.CreatedBy != "usr-1" || got.CreatedAt.Before(started) {
				t.Errorf("first choice and recorder were not kept: %+v", got)
			}
		})
	}
}

func TestDecisionVersions_UnknownDecision(t *testing.T) {
	ctx := context.Background()
	for _, b := range decisionBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			if err := b.conn.Decisions.AttachOutcome(ctx, "dc-none", "oc-1", domain.WrittenBy{}); err == nil || !strings.Contains(err.Error(), "not found") {
				t.Errorf("attach to an unknown decision: %v", err)
			}
			if _, err := b.conn.Decisions.ListVersions(ctx, "dc-none"); err == nil || !strings.Contains(err.Error(), "not found") {
				t.Errorf("versions of an unknown decision: %v", err)
			}
		})
	}
}

// An older mnemos does not know the versions. A decision from before them, or
// one it changed since, shows a state with an unknown author instead of a wrong
// one, and the next change saves that state.
func TestDecisionVersions_StatesFromAnOlderMnemos(t *testing.T) {
	ctx := context.Background()
	for _, b := range decisionBackends(t) {
		db, ok := b.conn.Raw.(*sql.DB)
		if !ok {
			continue // the memory store has no older version on the same data
		}
		t.Run(b.name, func(t *testing.T) {
			agent := domain.WrittenBy{Kind: domain.WriterAgent, ID: "codex"}
			d := domain.Decision{ID: "dc-old", Statement: "one", RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now(), CreatedBy: "usr-1"}
			if err := b.conn.Decisions.Append(ctx, d, agent); err != nil {
				t.Fatal(err)
			}
			older := func(stmt string) {
				t.Helper()
				if _, err := db.ExecContext(ctx, stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			older(`DELETE FROM decision_versions WHERE decision_id = 'dc-old'`)

			before := versionsOf(t, b.conn, "dc-old")
			if len(before) != 1 || before[0].Change != domain.DecisionImported || before[0].By != (domain.WrittenBy{Kind: domain.WriterUnknown, ID: "usr-1"}) || before[0].At.IsZero() {
				t.Fatalf("a decision from before: %+v", before)
			}

			d.Statement = "two"
			if err := b.conn.Decisions.Append(ctx, d, agent); err != nil {
				t.Fatal(err)
			}
			older(`UPDATE decisions SET statement = 'three' WHERE id = 'dc-old'`)
			seen := versionsOf(t, b.conn, "dc-old")
			if len(seen) != 3 || seen[2].State.Statement != "three" || seen[2].By != (domain.WrittenBy{Kind: domain.WriterUnknown}) || !seen[2].At.IsZero() {
				t.Fatalf("a change by an older mnemos: %+v", seen)
			}

			d.Statement = "four"
			if err := b.conn.Decisions.Append(ctx, d, agent); err != nil {
				t.Fatal(err)
			}
			var statements []string
			for _, v := range versionsOf(t, b.conn, "dc-old") {
				statements = append(statements, string(v.Change)+" "+v.State.Statement)
			}
			if want := []string{"imported one", "revised two", "imported three", "revised four"}; !reflect.DeepEqual(statements, want) {
				t.Errorf("versions %v, want %v", statements, want)
			}
		})
	}
}

// Writers at the same time each get a version of their own, and none is lost.
func TestDecisionVersions_WritersAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	const writers, rounds = 6, 10
	for _, b := range decisionBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			// A libSQL file does not wait for another writer; it says so.
			busy := func(err error) bool {
				return b.name == "libsql" && strings.Contains(err.Error(), "SQLITE_BUSY")
			}
			if err := b.conn.Decisions.Append(ctx, domain.Decision{
				ID: "dc-race", Statement: "writer first", RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now(),
			}, domain.WrittenBy{ID: "agent-first"}); err != nil {
				t.Fatal(err)
			}

			// Somebody who reads meanwhile must not see a change without an author.
			done := make(chan struct{})
			var reader sync.WaitGroup
			reader.Go(func() {
				for {
					select {
					case <-done:
						return
					default:
					}
					versions, err := b.conn.Decisions.ListVersions(ctx, "dc-race")
					if err != nil {
						if !busy(err) {
							t.Errorf("read: %v", err)
							return
						}
						continue
					}
					if slices.Contains(changesOf(versions), domain.DecisionImported) {
						t.Errorf("a reader saw a change without an author: %v", changesOf(versions))
						return
					}
				}
			})

			var accepted atomic.Int64
			var wg sync.WaitGroup
			for i := range writers {
				wg.Go(func() {
					for round := range rounds {
						name := fmt.Sprintf("%d-%d", i, round)
						err := b.conn.Decisions.Append(ctx, domain.Decision{
							ID: "dc-race", Statement: "writer " + name, RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now(),
						}, domain.WrittenBy{Kind: domain.WriterAgent, ID: "agent-" + name})
						switch {
						case err == nil:
							accepted.Add(1)
						case !busy(err):
							t.Errorf("writer %s: %v", name, err)
						}
					}
				})
			}
			wg.Wait()
			close(done)
			reader.Wait()

			versions := versionsOf(t, b.conn, "dc-race")
			if want := 1 + int(accepted.Load()); len(versions) != want {
				t.Fatalf("%d versions for %d accepted writes: %v", len(versions), want, changesOf(versions))
			}
			for _, v := range versions {
				if want := "writer " + strings.TrimPrefix(v.By.ID, "agent-"); v.State.Statement != want {
					t.Errorf("version %d by %s says %q", v.Version, v.By.ID, v.State.Statement)
				}
			}
		})
	}
}

func TestDecisionVersions_GoWithTheirDecision(t *testing.T) {
	ctx := context.Background()
	for _, b := range decisionBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			d := domain.Decision{ID: "dc-gone", Statement: "s", RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now()}
			if err := b.conn.Decisions.Append(ctx, d, domain.WrittenBy{}); err != nil {
				t.Fatal(err)
			}
			if err := b.conn.Decisions.DeleteAll(ctx); err != nil {
				t.Fatal(err)
			}
			d.Statement = "again"
			if err := b.conn.Decisions.Append(ctx, d, domain.WrittenBy{}); err != nil {
				t.Fatal(err)
			}
			if versions := versionsOf(t, b.conn, "dc-gone"); len(versions) != 1 || versions[0].State.Statement != "again" {
				t.Errorf("versions of the deleted decision are still there: %+v", versions)
			}
		})
	}
}

// The first writers of a decision find nothing to wait for. One of them records
// it, the others revise it, and none of them is lost.
func TestDecisionVersions_FirstWritersAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	const writers, rounds = 6, 5
	for _, b := range decisionBackends(t) {
		if b.name == "libsql" {
			continue // refuses all but one writer, see the test above
		}
		t.Run(b.name, func(t *testing.T) {
			for round := range rounds {
				id := fmt.Sprintf("dc-first-%d", round)
				var wg sync.WaitGroup
				for i := range writers {
					wg.Go(func() {
						if err := b.conn.Decisions.Append(ctx, domain.Decision{
							ID: id, Statement: fmt.Sprintf("writer %d", i), RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now(),
						}, domain.WrittenBy{ID: fmt.Sprintf("agent-%d", i)}); err != nil {
							t.Errorf("writer %d: %v", i, err)
						}
					})
				}
				wg.Wait()
				changes := changesOf(versionsOf(t, b.conn, id))
				if len(changes) != writers || changes[0] != domain.DecisionRecorded || slices.Contains(changes, domain.DecisionImported) {
					t.Errorf("round %d: %v", round, changes)
				}
			}
		})
	}
}

// A writer that waits longer than its caller allows gives up with an error and
// changes nothing.
func TestDecisionVersions_AWriterThatWaitsTooLongGivesUp(t *testing.T) {
	ctx := context.Background()
	for _, b := range decisionBackends(t) {
		if b.name != "postgres" && b.name != "mysql" {
			continue // the others lock the whole file or nothing
		}
		t.Run(b.name, func(t *testing.T) {
			d := domain.Decision{ID: "dc-wait", Statement: "before", RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now()}
			if err := b.conn.Decisions.Append(ctx, d, domain.WrittenBy{}); err != nil {
				t.Fatal(err)
			}
			tx, err := b.conn.Raw.(*sql.DB).BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.ExecContext(ctx, "UPDATE decisions SET plan = plan WHERE id = 'dc-wait'"); err != nil {
				t.Fatal(err)
			}
			var held string
			if err := tx.QueryRowContext(ctx, "SELECT id FROM decisions WHERE id = 'dc-wait' FOR UPDATE").Scan(&held); err != nil {
				t.Fatal(err)
			}

			d.Statement = "after"
			short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			started := time.Now()
			err = b.conn.Decisions.Append(short, d, domain.WrittenBy{})
			if took := time.Since(started); err == nil || took > 10*time.Second {
				t.Errorf("a blocked writer returned %v after %v", err, took)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if versions := versionsOf(t, b.conn, "dc-wait"); len(versions) != 1 || versions[0].State.Statement != "before" {
				t.Errorf("the writer that gave up left %+v", versions)
			}
			// And nothing stays locked behind it.
			if err := b.conn.Decisions.Append(ctx, d, domain.WrittenBy{}); err != nil {
				t.Errorf("the next writer: %v", err)
			}
		})
	}
}

// Reading many decisions at once gives what reading each of them gives, on
// every backend and beyond the size of one read.
func TestListStoredVersions(t *testing.T) {
	ctx := context.Background()
	for _, b := range decisionBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			ids := []string{"dc-none"}
			for _, id := range []string{"dc-one", "dc-two"} {
				d := domain.Decision{ID: id, Statement: "first", RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now()}
				for _, d.Statement = range []string{"first", "second"} {
					if err := b.conn.Decisions.Append(ctx, d, domain.WrittenBy{Kind: domain.WriterAgent, ID: id}); err != nil {
						t.Fatal(err)
					}
				}
				ids = append(ids, id)
			}
			for i := range 600 { // more than one read holds
				ids = append(ids, fmt.Sprintf("dc-missing-%d", i))
			}
			slices.Reverse(ids)
			got, err := b.conn.Decisions.ListStoredVersions(ctx, ids)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 {
				t.Errorf("versions of %d decisions, want 2", len(got))
			}
			for _, id := range []string{"dc-one", "dc-two"} {
				if want := versionsOf(t, b.conn, id); !reflect.DeepEqual(got[id], want) {
					t.Errorf("%s:\n%+v\nwant\n%+v", id, got[id], want)
				}
			}
			if none, err := b.conn.Decisions.ListStoredVersions(ctx, nil); err != nil || len(none) != 0 {
				t.Errorf("without ids: %v, %v", none, err)
			}
		})
	}
}

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

func outcomeFor(decision, n string, result domain.OutcomeResult) domain.DecisionOutcome {
	at := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	return domain.DecisionOutcome{
		DecisionID: decision,
		Action:     domain.Action{ID: "ac-" + n, Kind: domain.ActionKindCustom, Subject: "decision:" + decision, Actor: "usr-1", At: at, CreatedBy: "usr-1"},
		Outcome:    domain.Outcome{ID: "oc-" + n, ActionID: "ac-" + n, Result: result, Notes: "seen", ObservedAt: at, CreatedBy: "usr-1"},
	}
}

// outcomeState is everything that recording an outcome writes.
type outcomeState struct {
	Actions, Outcomes int64
	Edges             []string
	OutcomeID         string
	Versions          int
}

func outcomeStateOf(t *testing.T, conn *store.Conn, decision string) outcomeState {
	t.Helper()
	ctx := context.Background()
	var s outcomeState
	var err error
	if s.Actions, err = conn.Actions.CountAll(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Outcomes, err = conn.Outcomes.CountAll(ctx); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []domain.RelationshipType{domain.RelationshipTypeActionOf, domain.RelationshipTypeOutcomeOf, domain.RelationshipTypeValidates, domain.RelationshipTypeRefutes} {
		edges, err := conn.EntityRels.ListByKind(ctx, string(kind))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range edges {
			s.Edges = append(s.Edges, e.FromID+" "+string(e.Kind)+" "+e.ToID)
		}
	}
	slices.Sort(s.Edges)
	d, err := conn.Decisions.GetByID(ctx, decision)
	if err != nil {
		t.Fatal(err)
	}
	s.OutcomeID, s.Versions = d.OutcomeID, len(versionsOf(t, conn, decision))
	return s
}

// The action, the outcome, their edges and the link to the decision are written
// together or not at all, on every backend.
func TestRecordDecisionOutcome_AcrossBackends(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	by := domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", Session: "s-1"}
	for _, b := range openBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			for _, id := range []string{"cl-o1", "cl-o2"} {
				if err := b.conn.Claims.Upsert(ctx, []domain.Claim{{ID: id, Text: id, Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive, Confidence: 0.5, CreatedAt: at}}); err != nil {
					t.Fatal(err)
				}
			}
			d := domain.Decision{ID: "dc-o", Statement: "ship it", RiskLevel: domain.RiskLevelLow, Beliefs: []string{"cl-o1", "cl-o2"}, ChosenAt: at, CreatedBy: "usr-1"}
			if err := b.conn.Decisions.Append(ctx, d, by); err != nil {
				t.Fatal(err)
			}
			before := outcomeStateOf(t, b.conn, "dc-o")

			broken := outcomeFor("dc-o", "x", "great")
			foreign := outcomeFor("dc-o", "x", domain.OutcomeResultSuccess)
			foreign.Outcome.ActionID = "ac-other"
			for name, c := range map[string]struct {
				rec  domain.DecisionOutcome
				want error
			}{
				"no such decision":  {outcomeFor("dc-none", "x", domain.OutcomeResultSuccess), domain.ErrDecisionNotFound},
				"unknown result":    {broken, nil},
				"somebody's action": {foreign, nil},
			} {
				err := b.conn.Decisions.RecordOutcome(ctx, c.rec, by)
				if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
					t.Errorf("%s: got %v, want %v", name, err, c.want)
				}
				if after := outcomeStateOf(t, b.conn, "dc-o"); !reflect.DeepEqual(after, before) {
					t.Fatalf("%s left something behind:\n%+v\n%+v", name, before, after)
				}
			}

			if err := b.conn.Decisions.RecordOutcome(ctx, outcomeFor("dc-o", "1", domain.OutcomeResultSuccess), by); err != nil {
				t.Fatal(err)
			}
			first := outcomeStateOf(t, b.conn, "dc-o")
			want := outcomeState{
				Actions: before.Actions + 1, Outcomes: before.Outcomes + 1, OutcomeID: "oc-1", Versions: 2,
				Edges: []string{"ac-1 action_of oc-1", "oc-1 outcome_of ac-1", "oc-1 validates cl-o1", "oc-1 validates cl-o2"},
			}
			if !reflect.DeepEqual(first, want) {
				t.Fatalf("after recording:\n got %+v\nwant %+v", first, want)
			}

			// Not over an outcome that is there, unless asked.
			second := outcomeFor("dc-o", "2", domain.OutcomeResultFailure)
			if err := b.conn.Decisions.RecordOutcome(ctx, second, by); !errors.Is(err, domain.ErrDecisionHasOutcome) {
				t.Errorf("second outcome: %v, want %v", err, domain.ErrDecisionHasOutcome)
			}
			if after := outcomeStateOf(t, b.conn, "dc-o"); !reflect.DeepEqual(after, first) {
				t.Fatalf("a refused outcome left something behind:\n%+v\n%+v", first, after)
			}

			// Replaced: the beliefs follow the new outcome only; the old one is
			// still stored and in the versions.
			second.Replace = true
			if err := b.conn.Decisions.RecordOutcome(ctx, second, by); err != nil {
				t.Fatal(err)
			}
			want = outcomeState{
				Actions: before.Actions + 2, Outcomes: before.Outcomes + 2, OutcomeID: "oc-2", Versions: 3,
				Edges: []string{"ac-1 action_of oc-1", "ac-2 action_of oc-2", "oc-1 outcome_of ac-1", "oc-2 outcome_of ac-2", "oc-2 refutes cl-o1", "oc-2 refutes cl-o2"},
			}
			if got := outcomeStateOf(t, b.conn, "dc-o"); !reflect.DeepEqual(got, want) {
				t.Fatalf("after replacing:\n got %+v\nwant %+v", got, want)
			}
			if v := versionsOf(t, b.conn, "dc-o"); v[1].State.OutcomeID != "oc-1" || v[2].Change != domain.DecisionOutcomeAttached || v[2].By != by {
				t.Errorf("versions: %+v", v)
			}
		})
	}
}

// A write that fails late takes everything before it back.
func TestRecordDecisionOutcome_AFailureOnTheWayLeavesNothing(t *testing.T) {
	ctx := context.Background()
	by := domain.WrittenBy{Kind: domain.WriterPerson, ID: "usr-1"}
	for _, table := range []string{"actions", "outcomes", "entity_relationships"} {
		t.Run(table, func(t *testing.T) {
			conn, err := store.Open(ctx, "sqlite://"+parityStorePath(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			d := domain.Decision{ID: "dc-f", Statement: "ship it", RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now(), CreatedBy: "usr-1"}
			if err := conn.Decisions.Append(ctx, d, by); err != nil {
				t.Fatal(err)
			}
			before := outcomeStateOf(t, conn, "dc-f")
			db := conn.Raw.(*sql.DB)
			if _, err := db.ExecContext(ctx, "CREATE TRIGGER stop BEFORE INSERT ON "+table+" BEGIN SELECT RAISE(ABORT, 'disk full'); END"); err != nil {
				t.Fatal(err)
			}
			if err := conn.Decisions.RecordOutcome(ctx, outcomeFor("dc-f", "1", domain.OutcomeResultSuccess), by); err == nil {
				t.Fatal("the failed write was not reported")
			}
			if after := outcomeStateOf(t, conn, "dc-f"); !reflect.DeepEqual(after, before) {
				t.Errorf("left something behind:\n%+v\n%+v", before, after)
			}
		})
	}
}

// The relationships of an outcome are the same ones when written again, also
// next to those an earlier mnemos wrote under other ids.
func TestOutcomeEdges_WrittenAgainOnEveryBackend(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	for _, b := range openBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			edges := domain.OutcomeActionEdges(domain.Outcome{ID: "oc-e", ActionID: "ac-e"}, "usr-1", at)
			older := slices.Clone(edges)
			older[1].ID = "er_older"
			for _, batch := range [][]domain.EntityRelationship{edges[:1], older[1:], edges, edges} {
				if err := b.conn.EntityRels.Upsert(ctx, batch); err != nil {
					t.Fatal(err)
				}
			}
			n := 0
			for _, kind := range []domain.RelationshipType{domain.RelationshipTypeActionOf, domain.RelationshipTypeOutcomeOf} {
				got, err := b.conn.EntityRels.ListByKind(ctx, string(kind))
				if err != nil {
					t.Fatal(err)
				}
				n += len(got)
			}
			if n != 2 {
				t.Errorf("%d relationships, want 2", n)
			}
		})
	}
}

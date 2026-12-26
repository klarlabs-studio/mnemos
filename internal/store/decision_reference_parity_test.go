package store_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

func refsOf(t *testing.T, conn *store.Conn, id string) []string {
	t.Helper()
	found, err := conn.DecisionRefs.List(context.Background(), []string{"dc-missing", id})
	if err != nil {
		t.Fatal(err)
	}
	if len(found["dc-missing"]) != 0 {
		t.Errorf("a decision nobody recorded has references: %v", found["dc-missing"])
	}
	var out []string
	for _, r := range found[id] {
		if time.Since(r.At).Abs() > time.Hour || r.At.Location() != time.UTC {
			t.Errorf("%s was linked at %v", r, r.At)
		}
		out = append(out, fmt.Sprintf("%s %s by %s:%s/%s/%s", r.Reference, r.Origin, r.By.Kind, r.By.ID, r.By.Session, r.By.ForUser))
	}
	return out
}

// The life of a reference is the same on every backend. The first author stays,
// a suggestion becomes a given reference only when somebody accepts it, and a
// removed one stays readable in the history.
func TestDecisionReferences_AcrossBackends(t *testing.T) {
	ctx := context.Background()
	agent := domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", Session: "s-1", ForUser: "usr_1"}
	person := domain.WrittenBy{Kind: domain.WriterPerson, ID: "usr_1"}
	task := domain.Reference{Kind: domain.ReferenceTask, Ref: "o/r#1"}
	pull := domain.Reference{Kind: domain.ReferencePullRequest, Ref: "o/r#1"}
	upper := domain.Reference{Kind: domain.ReferenceADR, Ref: "o/r:docs/ADR.md"}
	lower := domain.Reference{Kind: domain.ReferenceADR, Ref: "o/r:docs/adr.md"}
	for _, b := range decisionBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			conn, refs := b.conn, b.conn.DecisionRefs
			seedDecisions(t, conn, "dc-1", "dc-2")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(refs.Add(ctx, "dc-1", []domain.Reference{{Kind: domain.ReferenceTask, Ref: "O/R#1"}, task}, domain.ReferenceGiven, agent))
			must(refs.Add(ctx, "dc-1", []domain.Reference{task}, domain.ReferenceGiven, person))
			must(refs.Add(ctx, "dc-1", []domain.Reference{task, pull, upper}, domain.ReferenceSuggested, domain.WrittenBy{}))
			must(refs.Add(ctx, "dc-1", []domain.Reference{upper, lower}, domain.ReferenceGiven, person))
			must(refs.Add(ctx, "dc-2", []domain.Reference{pull}, domain.ReferenceGiven, person))

			got := refsOf(t, conn, "dc-1")
			want := []string{
				"task=o/r#1 given by agent:claude-code/s-1/usr_1",
				"pull_request=o/r#1 suggested by unknown://",
				"adr=o/r:docs/ADR.md given by person:usr_1//",
				"adr=o/r:docs/adr.md given by person:usr_1//",
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("references:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}

			for _, tt := range []struct {
				search    []domain.Reference
				suggested bool
				want      []string
			}{
				{[]domain.Reference{task}, false, []string{"dc-1"}},
				{[]domain.Reference{pull}, false, []string{"dc-2"}},
				{[]domain.Reference{pull}, true, []string{"dc-1", "dc-2"}},
				{[]domain.Reference{task, pull}, false, []string{"dc-1", "dc-2"}},
				{[]domain.Reference{{Kind: domain.ReferenceTask, Ref: "o/r#2"}}, true, nil},
				{nil, true, nil},
			} {
				if got, err := refs.DecisionsWith(ctx, tt.search, tt.suggested); err != nil || !reflect.DeepEqual(got, tt.want) {
					t.Errorf("search %v, suggested %v: %v, %v; want %v", tt.search, tt.suggested, got, err, tt.want)
				}
			}

			must(refs.Remove(ctx, "dc-1", upper, agent))
			if err := refs.Remove(ctx, "dc-1", upper, agent); !errors.Is(err, domain.ErrReferenceNotFound) {
				t.Errorf("removing it twice: %v", err)
			}
			if got := refsOf(t, conn, "dc-1"); len(got) != 3 || !strings.Contains(got[2], "adr.md") {
				t.Errorf("after removing one: %v", got)
			}
			history, err := refs.History(ctx, "dc-1")
			must(err)
			var lines []string
			for _, h := range history {
				lines = append(lines, fmt.Sprintf("%s %s %s:%s", h.Change, h.Reference, h.By.Kind, h.By.ID))
			}
			if want := []string{
				"given task=o/r#1 agent:claude-code", "suggested pull_request=o/r#1 unknown:", "suggested adr=o/r:docs/ADR.md unknown:",
				"accepted adr=o/r:docs/ADR.md person:usr_1", "given adr=o/r:docs/adr.md person:usr_1", "removed adr=o/r:docs/ADR.md agent:claude-code",
			}; !reflect.DeepEqual(lines, want) {
				t.Errorf("history:\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
			}

			// Recording the decision again keeps its references.
			seedDecisions(t, conn, "dc-1")
			if got := refsOf(t, conn, "dc-1"); len(got) != 3 {
				t.Errorf("after recording again: %v", got)
			}
		})
	}
}

// What is refused changes nothing, on every backend.
func TestDecisionReferences_RefusedWhole(t *testing.T) {
	ctx := context.Background()
	numbered := func(from, to int) []domain.Reference {
		var out []domain.Reference
		for i := from; i <= to; i++ {
			out = append(out, domain.Reference{Kind: domain.ReferenceTask, Ref: fmt.Sprintf("o/r#%d", i)})
		}
		return out
	}
	for _, b := range decisionBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			refs := b.conn.DecisionRefs
			seedDecisions(t, b.conn, "dc-full")
			for name, tt := range map[string]struct {
				id   string
				add  []domain.Reference
				want error
			}{
				"a missing decision": {"dc-none", numbered(1, 1), domain.ErrDecisionNotFound},
				"an unclear form":    {"dc-full", append(numbered(1, 2), domain.Reference{Kind: domain.ReferenceTask, Ref: "#3"}), domain.ErrInvalidReference},
				"one too many":       {"dc-full", numbered(1, domain.MaxDecisionReferences+1), domain.ErrTooManyReferences},
			} {
				if err := refs.Add(ctx, tt.id, tt.add, domain.ReferenceGiven, domain.WrittenBy{}); !errors.Is(err, tt.want) {
					t.Errorf("%s: %v", name, err)
				}
				if got := refsOf(t, b.conn, "dc-full"); len(got) != 0 {
					t.Errorf("%s left %v", name, got)
				}
			}
			if err := refs.Remove(ctx, "dc-none", numbered(1, 1)[0], domain.WrittenBy{}); !errors.Is(err, domain.ErrDecisionNotFound) {
				t.Errorf("removing from a missing decision: %v", err)
			}
			// The last free place can be filled, by suggestions too, and what is
			// already there does not count twice.
			if err := refs.Add(ctx, "dc-full", numbered(1, domain.MaxDecisionReferences), domain.ReferenceSuggested, domain.WrittenBy{}); err != nil {
				t.Fatal(err)
			}
			if err := refs.Add(ctx, "dc-full", numbered(1, domain.MaxDecisionReferences), domain.ReferenceGiven, domain.WrittenBy{}); err != nil {
				t.Errorf("accepting all: %v", err)
			}
			if err := refs.Add(ctx, "dc-full", numbered(100, 100), domain.ReferenceGiven, domain.WrittenBy{}); !errors.Is(err, domain.ErrTooManyReferences) {
				t.Errorf("one more: %v", err)
			}
		})
	}
}

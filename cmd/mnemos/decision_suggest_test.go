package main

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
)

func TestSuggestReferences(t *testing.T) {
	ctx := context.Background()
	_, conn := openTestStore(t)
	gw := wrapTestWriter(t, conn)
	by := domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code"}
	now := time.Now().UTC()
	record := func(id, statement, reasoning string) {
		t.Helper()
		if err := conn.Decisions.Append(ctx, domain.Decision{ID: id, Statement: statement, Reasoning: reasoning, RiskLevel: domain.RiskLevelLow, ChosenAt: now}, by); err != nil {
			t.Fatal(err)
		}
	}
	record("dc_a", "do o/r#1", "see https://github.com/o/r/pull/2, o/r#3 and #4")
	record("dc_b", "no link here", "")
	given := domain.Reference{Kind: domain.ReferencePullRequest, Ref: "o/r#1"}
	if err := conn.DecisionRefs.Add(ctx, "dc_a", []domain.Reference{given}, domain.ReferenceGiven, by); err != nil {
		t.Fatal(err)
	}

	got, err := suggestReferences(ctx, gw, "")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, s := range got.Suggested {
		found = append(found, s.DecisionID+" "+s.Reference)
	}
	// o/r#1 is given already, as a pull request: not suggested again as a task.
	if want := []string{"dc_a pull_request=o/r#2", "dc_a task=o/r#3"}; !slices.Equal(found, want) {
		t.Fatalf("suggested %v, want %v", found, want)
	}
	if len(got.NoRepository) != 1 || got.NoRepository[0].DecisionID != "dc_a" || !slices.Equal(got.NoRepository[0].Numbers, []string{"#4"}) {
		t.Errorf("no repository: %+v", got.NoRepository)
	}
	refs, err := conn.DecisionRefs.List(ctx, []string{"dc_a"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs["dc_a"] {
		if want := domain.ReferenceSuggested; r.Reference != given && r.Origin != want {
			t.Errorf("%s is %s, want %s", r.Reference, r.Origin, want)
		}
	}
	// A suggestion is not a fact: a search leaves it out unless asked.
	if ids, err := conn.DecisionRefs.DecisionsWith(ctx, []domain.Reference{{Kind: domain.ReferenceTask, Ref: "o/r#3"}}, false); err != nil || len(ids) != 0 {
		t.Errorf("a suggestion counts: %v %v", ids, err)
	}

	// Once is enough, and what was taken away stays away.
	if err := conn.DecisionRefs.Remove(ctx, "dc_a", domain.Reference{Kind: domain.ReferenceTask, Ref: "o/r#3"}, by); err != nil {
		t.Fatal(err)
	}
	if again, err := suggestReferences(ctx, gw, "dc_a"); err != nil || len(again.Suggested) != 0 {
		t.Errorf("again: %+v %v", again, err)
	}
	if _, err := suggestReferences(ctx, gw, "dc_missing"); err == nil {
		t.Error("a decision that is not stored was accepted")
	}
}

// A decision holds 32 references; what does not fit is named.
func TestSuggestReferences_NamesWhatDoesNotFit(t *testing.T) {
	ctx := context.Background()
	_, conn := openTestStore(t)
	text := ""
	for n := 100; n < 100+domain.MaxDecisionReferences+2; n++ {
		text += " o/r#" + strconv.Itoa(n)
	}
	if err := conn.Decisions.Append(ctx, domain.Decision{ID: "dc_many", Statement: text, RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now()}, domain.WrittenBy{}); err != nil {
		t.Fatal(err)
	}
	got, err := suggestReferences(ctx, wrapTestWriter(t, conn), "dc_many")
	if err != nil || len(got.Suggested) != domain.MaxDecisionReferences || len(got.NoRoom) != 2 {
		t.Fatalf("%d suggested, %d without room, %v", len(got.Suggested), len(got.NoRoom), err)
	}
}

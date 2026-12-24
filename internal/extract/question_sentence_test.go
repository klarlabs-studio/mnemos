package extract

import (
	"slices"
	"testing"
)

// TestSentences_DropUnansweredQuestions (#617 b): a sentence that ends in a
// question mark asks; it does not assert. The splitter used to drop the mark
// and keep the words, so "The queue drains every five minutes?" was stored as
// a fact and, through integrity's use of the same sentences, verified one.
func TestSentences_DropUnansweredQuestions(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"The queue drains every five minutes?", nil},
		{"The queue drains every five minutes. Does it drain on weekends?", []string{"The queue drains every five minutes"}},
		{"Is the relay healthy? The relay restarts nightly!", []string{"The relay restarts nightly"}},
		{"Version 2.3 ships the exporter. Who owns it?", []string{"Version 2.3 ships the exporter"}},
		{"Who owns the exporter? 3 teams share the exporter.", []string{"3 teams share the exporter"}},
		{"Is the relay healthy?\nThe relay restarts nightly.", []string{"The relay restarts nightly"}},
		{"Is the relay healthy? \nThe relay restarts nightly.", []string{"The relay restarts nightly"}},
		{"The relay restarts nightly. Is it healthy?  ", []string{"The relay restarts nightly"}},
	} {
		got := Sentences(tc.in)
		if !slices.Equal(got, tc.want) {
			t.Errorf("Sentences(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestSentences_QuestionMarkThatEndsNoSentence (#617 review): a question mark
// is a sentence end only where a question can end. Directly followed by a
// letter, digit or one of = & / % # - _ it is part of a word or an address;
// before a space it ends a question only if the next word starts with a
// capital letter or a digit; inside open brackets it ends nothing. In each
// of these the sentence stays whole: the splitter used to cut it there, and
// dropping questions would then have lost its first half.
func TestSentences_QuestionMarkThatEndsNoSentence(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"The dashboard lives at https://grafana.example/d?tab=cost and shows spend.",
			[]string{"The dashboard lives at https://grafana.example/d?tab=cost and shows spend"}},
		{"Requests to /api/v1/users?limit=50 return at most fifty rows.",
			[]string{"Requests to /api/v1/users?limit=50 return at most fifty rows"}},
		{"The field is declared as string? in the schema and stays optional.",
			[]string{"The field is declared as string? in the schema and stays optional"}},
		{"The relay (still needed?) restarts nightly.",
			[]string{"The relay (still needed?) restarts nightly"}},
		{"Search /find?q=a&page=2 for the runbook. Who owns it?",
			[]string{"Search /find?q=a&page=2 for the runbook"}},
		{"The relay [owner: ops? or infra?] restarts nightly. Is it healthy? It restarts at 02:00 UTC.",
			[]string{"The relay [owner: ops? or infra?] restarts nightly", "It restarts at 02:00 UTC"}},
	} {
		got := Sentences(tc.in)
		if !slices.Equal(got, tc.want) {
			t.Errorf("Sentences(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

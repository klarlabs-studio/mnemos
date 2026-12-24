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
	} {
		got := Sentences(tc.in)
		if !slices.Equal(got, tc.want) {
			t.Errorf("Sentences(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

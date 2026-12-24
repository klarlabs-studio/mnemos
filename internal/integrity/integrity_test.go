package integrity

import (
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
)

func TestClassify(t *testing.T) {
	stored := map[string]bool{"ev_ok": true, "ev_retracted": true}
	retracted := map[string]bool{"ev_retracted": true}
	closed := []domain.ClosedEvidence{{BeliefEvidence: domain.BeliefEvidence{ClaimID: "c", EventID: "ev_old"}, ClosedAt: time.Unix(0, 0), Reason: "merged"}}
	cases := []struct {
		name   string
		live   []string
		closed []domain.ClosedEvidence
		want   Class
		// explains and notExplains are fragments the explanation must and
		// must not contain.
		explains, notExplains []string
	}{
		{"backed", []string{"ev_ok"}, nil, ClassSupported, nil, nil},
		{"backed despite one dangling link", []string{"ev_ok", "ev_gone"}, nil, ClassSupported, nil, nil},
		{"only dangling links", []string{"ev_gone"}, nil, ClassMissingSource, []string{"not stored"}, nil},
		{"only retracted sources", []string{"ev_retracted"}, nil, ClassUnsupported,
			[]string{"every linked source is retracted"}, []string{"not stored"}},
		{"retracted and dangling", []string{"ev_retracted", "ev_gone"}, nil, ClassUnsupported,
			[]string{"retracted", "not stored"}, []string{"every linked source is retracted"}},
		{"every link closed", nil, closed, ClassUnsupported, []string{"closed"}, nil},
		{"never linked", nil, nil, ClassMissingLink, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := Classify(Facts{
				ClaimID: "c", LiveEventIDs: tc.live, Closed: tc.closed,
				Stored:    func(id string) bool { return stored[id] },
				Retracted: func(id string) bool { return retracted[id] },
			})
			if e.Class != tc.want {
				t.Fatalf("class = %s, want %s", e.Class, tc.want)
			}
			if e.AnswerEligible != (tc.want == ClassSupported) {
				t.Fatalf("answer_eligible = %v for %s", e.AnswerEligible, e.Class)
			}
			if e.Explanation == "" {
				t.Fatal("no explanation")
			}
			for _, f := range tc.explains {
				if !strings.Contains(e.Explanation, f) {
					t.Errorf("explanation %q does not say %q", e.Explanation, f)
				}
			}
			for _, f := range tc.notExplains {
				if strings.Contains(e.Explanation, f) {
					t.Errorf("explanation %q wrongly says %q", e.Explanation, f)
				}
			}
		})
	}
}

// TestStates pins what verifies a belief against an episode (#610): the
// belief is a whole sentence of the episode, split as extraction splits it, or
// a claim extraction yields from it. A word-bounded substring is not enough:
// it also matches inside a denial, a condition or a quotation, and would make
// a belief the episode does not assert answer support.
func TestStates(t *testing.T) {
	const belief = "the queue drains every five minutes"
	const dashboard = "The dashboard lives at https://grafana.example/d?tab=cost and shows spend."
	for _, tc := range []struct {
		name, content, text string
		want                bool
	}{
		{"plain sentence", "Notes. The queue drains every five minutes. End.", belief, true},
		{"the whole episode", "The queue drains every five minutes.", belief, true},
		{"a denial", "It is false that the queue drains every five minutes.", belief, false},
		{"a condition", "If the backlog grows, the queue drains every five minutes.", belief, false},
		{"a quotation", `Bob claimed "the queue drains every five minutes" in the review.`, belief, false},
		{"a reported claim", "Nobody believes the queue drains every five minutes anymore.", belief, false},
		{"a paraphrase", "The queue drains every five minutes", "Billing drains its queue each five minutes", false},
		{"inside a hyphenated word", "The cache-warmer runs", "warmer runs", false},
		{"inside a word", "rerun the job", "run the job", false},
		{"blank belief", "anything", "  ", false},
		{"a question bound to its answer", "assistant: Which region hosts the primary database?\nuser: eu-west-1.",
			"Which region hosts the primary database? eu-west-1", true},
		// #617: a question asks, so it verifies nothing; a question mark
		// that ends no sentence leaves the sentence whole, and only the
		// whole sentence verifies.
		{"an unanswered question", "The queue drains every five minutes?", belief, false},
		{"an address with a query, whole", dashboard, "The dashboard lives at https://grafana.example/d?tab=cost and shows spend", true},
		{"an address with a query, its head", dashboard, "The dashboard lives at https://grafana.example/d", false},
		{"an address with a query, its tail", dashboard, "tab=cost and shows spend", false},
		{"a bracketed question", "The relay (still needed?) restarts nightly.", "The relay (still needed?) restarts nightly", true},
		// #625: a quoted question standing alone is dropped and the
		// sentence after it verifies on its own.
		{"after a quoted question", `"Does the queue drain?" The queue drains hourly.`, "The queue drains hourly", true},
		{"a quoted question", `"Does the queue drain?" The queue drains hourly.`, `"Does the queue drain?"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := States(tc.content, tc.text); got != tc.want {
				t.Errorf("States(%q, %q) = %v, want %v", tc.content, tc.text, got, tc.want)
			}
		})
	}
}

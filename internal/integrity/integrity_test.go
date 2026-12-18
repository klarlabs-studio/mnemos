package integrity

import (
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
	}{
		{"backed", []string{"ev_ok"}, nil, ClassSupported},
		{"backed despite one dangling link", []string{"ev_ok", "ev_gone"}, nil, ClassSupported},
		{"only dangling links", []string{"ev_gone"}, nil, ClassMissingSource},
		{"only retracted sources", []string{"ev_retracted"}, nil, ClassUnsupported},
		{"retracted and dangling", []string{"ev_retracted", "ev_gone"}, nil, ClassUnsupported},
		{"every link closed", nil, closed, ClassUnsupported},
		{"never linked", nil, nil, ClassMissingLink},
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
		})
	}
}

func TestStates(t *testing.T) {
	for _, tc := range []struct {
		content, text string
		want          bool
	}{
		{"Notes. The billing queue drains every five minutes. End.", "the billing queue drains every five minutes", true},
		{"The billing queue drains every five minutes", "Billing drains its queue each five minutes", false},
		{"The cache-warmer runs", "warmer runs", false},
		{"rerun the job", "run the job", false},
		{"anything", "  ", false},
	} {
		if got := States(tc.content, tc.text); got != tc.want {
			t.Errorf("States(%q, %q) = %v, want %v", tc.content, tc.text, got, tc.want)
		}
	}
}

package query

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
	_ "go.klarlabs.de/mnemos/internal/store/sqlite"
)

// Synthetic fixture for #612. Orchid, Juno and every fact about them are
// invented. Each negative question has a lexical distractor: a stored belief
// about the same subject that shares most of the question's words and
// answers nothing. The supported control must still cite its exact source.
var answerabilityFixture = []struct{ id, text string }{
	{"cl-orchid-region", "Orchid runs in the ap-south-2 region"},
	{"cl-orchid-runbook", "The Orchid region runbook covers Orchid failover drills"},
	{"cl-orchid-console-docs", "The Orchid docs explain who reviews changes to the Orchid admin console"},
	{"cl-orchid-logs", "Orchid writes structured audit logs"},
}

const (
	supportedControl = "Which region does Orchid run in?"
	// Lexical distractor: cl-orchid-console-docs covers orchid, admin and
	// console; nothing states who owns it.
	distractorOwner = "Who owns the Orchid admin console?"
	// Lexical distractor: cl-orchid-logs covers orchid, audit and logs;
	// nothing states where they are shipped.
	distractorShip = "Where does Orchid ship its audit logs?"
	// Unknown subject: nothing about Juno is stored.
	unknownSubject = "Who maintains the Juno scheduler?"
)

func TestTermCoverage(t *testing.T) {
	cases := []struct {
		question, text string
		want           float64
	}{
		{supportedControl, "Orchid runs in the ap-south-2 region", 1},
		// Frame words ("how many", "need") are not what the question asks about.
		{"How many approvals does an Orchid pull request need?", "Orchid requires two approvals before a pull request merges", 1},
		// Inflection: renamed/rename, dropped/drop.
		{"What was Orchid renamed to?", "We decided to rename Orchid to Iris", 1},
		{"Why did Orchid drop GraphQL?", "Orchid dropped GraphQL because caching was hard", 1},
		{distractorOwner, "The Orchid docs explain who reviews changes to the Orchid admin console", 0.75},
		{distractorShip, "Orchid writes structured audit logs", 0.75},
		// "What happened with" and "tell me" ask for whatever is known (#634).
		{"What happened with the deployment?", "The deployment did not succeed in production", 1},
		{"What's happening with the deployment?", "The deployment did not succeed in production", 1},
		{"Tell me about the deployment", "The deployment succeeded in production", 1},
		{"What do we know about response times?", "Response times averaged 45ms", 1},
		{"What happened with the login?", "The deployment succeeded in production", 0},
		{"What happened with the staging deployment?", "The deployment succeeded in production", 0.5},
		{"What happened?", "The deployment succeeded in production", 0},
		{unknownSubject, "Orchid runs in the ap-south-2 region", 0},
		// A question made only of function words names nothing to support.
		{"what is it?", "it is what it is", 0},
	}
	for _, tc := range cases {
		if got := TermCoverage(tc.question, tc.text); got != tc.want {
			t.Errorf("TermCoverage(%q, %q) = %v, want %v", tc.question, tc.text, got, tc.want)
		}
	}
}

func TestAssessAnswerability_ScopesSupportConfidenceToSupportingClaims(t *testing.T) {
	now := time.Now().UTC()
	claim := func(id, text string) domain.Claim {
		return domain.Claim{ID: id, Text: text, Credibility: 0.8, CreatedAt: now}
	}
	ans := domain.Answer{
		Claims: []domain.Claim{
			claim("a", "Orchid runs in the ap-south-2 region"),
			claim("x", "Tundra enables the response cache"),
			claim("y", "Tundra disables the response cache"),
		},
		// A contested pair that has nothing to do with the question.
		Contradictions: []domain.Relationship{{Type: domain.RelationshipTypeContradicts, FromClaimID: "x", ToClaimID: "y"}},
	}
	got := assessAnswerability(supportedControl, ans, now)
	if got.Answerability != domain.AnswerabilitySupported || !slices.Equal(got.SupportingClaimIDs, []string{"a"}) {
		t.Fatalf("answerability = %q supporting %v, want supported [a]", got.Answerability, got.SupportingClaimIDs)
	}
	alone := computeConfidence(ans.Claims[:1], nil, now)
	if got.SupportConfidence != alone {
		t.Errorf("SupportConfidence = %v, want %v: an unrelated contradiction must not lower the answer's confidence", got.SupportConfidence, alone)
	}
	if len(got.Claims) != 3 {
		t.Errorf("Claims = %d, want 3: assessment must not re-rank or drop candidates", len(got.Claims))
	}

	none := assessAnswerability(distractorOwner, ans, now)
	if none.Answerability != domain.AnswerabilityInsufficientEvidence || none.SupportConfidence != 0 || len(none.SupportingClaimIDs) != 0 {
		t.Errorf("unsupported: %q confidence %v supporting %v, want insufficient_evidence, 0, none",
			none.Answerability, none.SupportConfidence, none.SupportingClaimIDs)
	}
}

func openAnswerabilityBrain(t *testing.T) *store.Conn {
	t.Helper()
	ctx := context.Background()
	conn, err := store.Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "answerability.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	now := time.Now().UTC()
	for _, f := range answerabilityFixture {
		ev := domain.Event{ID: "ev-" + f.id, RunID: "answerability", SchemaVersion: "v1", SourceInputID: "answerability",
			Content: f.text, Timestamp: now, IngestedAt: now}
		if err := conn.Events.Append(ctx, ev); err != nil {
			t.Fatalf("append %s: %v", f.id, err)
		}
		cl := domain.Claim{ID: f.id, Text: f.text, Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive,
			Confidence: 0.8, TrustScore: 0.8, CreatedAt: now, ValidFrom: now.Add(-time.Hour)}
		if err := conn.Claims.Upsert(ctx, []domain.Claim{cl}); err != nil {
			t.Fatalf("upsert %s: %v", f.id, err)
		}
		if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: f.id, EventID: ev.ID}}); err != nil {
			t.Fatalf("evidence %s: %v", f.id, err)
		}
	}
	return conn
}

// TestEngineRecall_Answerability runs the fixture through the one recall entry
// point every surface shares.
func TestEngineRecall_Answerability(t *testing.T) {
	conn := openAnswerabilityBrain(t)
	engine := NewEngine(conn.Events.(eventLister), conn.Claims, conn.Relationships)
	ctx := context.Background()

	for _, tc := range []struct {
		question       string
		wantCandidates bool // a distractor must reach recall, or the case proves nothing
	}{
		{distractorOwner, true},
		{distractorShip, true},
		{unknownSubject, false},
	} {
		t.Run(tc.question, func(t *testing.T) {
			ans, err := engine.Recall(ctx, RecallRequest{Question: tc.question})
			if err != nil {
				t.Fatalf("recall: %v", err)
			}
			if ans.Answerability != domain.AnswerabilityInsufficientEvidence {
				t.Errorf("answerability = %q, want insufficient_evidence", ans.Answerability)
			}
			if len(ans.SupportingClaimIDs) != 0 || ans.SupportConfidence != 0 {
				t.Errorf("supporting %v confidence %v, want none and 0", ans.SupportingClaimIDs, ans.SupportConfidence)
			}
			if tc.wantCandidates && len(ans.Claims) == 0 {
				t.Errorf("no candidates retrieved: the lexical distractor never reached recall")
			}
		})
	}

	t.Run("supported control cites its exact source", func(t *testing.T) {
		ans, err := engine.Recall(ctx, RecallRequest{Question: supportedControl})
		if err != nil {
			t.Fatalf("recall: %v", err)
		}
		if ans.Answerability != domain.AnswerabilitySupported {
			t.Fatalf("answerability = %q, want supported", ans.Answerability)
		}
		if !slices.Equal(ans.SupportingClaimIDs, []string{"cl-orchid-region"}) {
			t.Errorf("supporting = %v, want exactly [cl-orchid-region]", ans.SupportingClaimIDs)
		}
		if ans.SupportConfidence <= 0 {
			t.Errorf("SupportConfidence = %v, want > 0", ans.SupportConfidence)
		}
	})
}

// failingEvents is a backend that cannot list events.
type failingEvents struct{ eventLister }

var errBackendDown = errors.New("backend down")

func (failingEvents) ListAll(context.Context) ([]domain.Event, error) { return nil, errBackendDown }
func (failingEvents) ListByRunID(context.Context, string) ([]domain.Event, error) {
	return nil, errBackendDown
}

// A failure is an error, never an insufficient_evidence answer: "the brain
// does not know" and "the brain could not be asked" must stay distinct.
func TestEngineRecall_BackendFailureIsNotInsufficientEvidence(t *testing.T) {
	conn := openAnswerabilityBrain(t)
	engine := NewEngine(failingEvents{conn.Events.(eventLister)}, conn.Claims, conn.Relationships)
	for _, run := range []string{"", "answerability"} {
		ans, err := engine.Recall(context.Background(), RecallRequest{Question: supportedControl, RunID: run})
		if err == nil {
			t.Fatalf("run %q: recall succeeded with answerability %q, want an error", run, ans.Answerability)
		}
		if ans.Answerability != "" {
			t.Errorf("run %q: failed recall carries answerability %q", run, ans.Answerability)
		}
	}
}

// TestStemTerm_FoldsBothSidesAlike: an inflected word and its base form must
// fold to the same term, or a belief that does contain every question term
// fails the strict rule (#622 review): "installed" folded to "instal" while
// "install" stayed "install".
func TestStemTerm_FoldsBothSidesAlike(t *testing.T) {
	for _, tc := range []struct{ inflected, base string }{
		{"installed", "install"},
		{"passed", "pass"},
		{"billed", "bill"},
		{"rolled", "roll"},
		{"called", "call"},
		{"dropped", "drop"},
		{"installing", "install"},
		{"passes", "pass"},
	} {
		if got, want := stemTerm(tc.inflected), stemTerm(tc.base); got != want {
			t.Errorf("stemTerm(%q) = %q, stemTerm(%q) = %q; want the same term", tc.inflected, got, tc.base, want)
		}
	}
	if TermCoverage("Who installed the Juno agent?", "Priya install the Juno agent") < 1 {
		t.Error("a belief containing every question term, inflected differently, does not cover the question")
	}
}

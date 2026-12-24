package mnemos

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/query"
)

// Capture-to-citation trace (#611).
//
// A recall miss says nothing about where the fact was lost. The source may
// never have been captured, extraction may have dropped the fact or split it
// from its subject, admission may have excluded the claim by scope or
// validity, or ranking may have put distractors above it. traceRecall walks
// one known fact through those stages, in order, against a real brain written
// through Remember and read through the engine's one recall entry point, and
// names the first stage that failed. Read the trace before tuning the ranker
// or backfilling data: they fix different stages.
//
// The trace records ids, counts, ranks and reason codes, never source or claim
// text, so it can be printed from a run over private data without leaking it.

// traceStage names a stage of the capture-to-citation path.
type traceStage string

const (
	stageCapture    traceStage = "capture"
	stageExtraction traceStage = "extraction"
	stageAdmission  traceStage = "admission"
	stageRank       traceStage = "rank"
	stageCitation   traceStage = "citation"
)

// traceFact identifies the fact being traced by terms that must all appear,
// case-insensitively, in the source episode and in a claim that states it.
// The terms are matched in memory and never recorded.
type traceFact struct {
	Terms []string
}

func (f traceFact) in(text string) bool {
	lower := strings.ToLower(text)
	for _, term := range f.Terms {
		if !strings.Contains(lower, strings.ToLower(term)) {
			return false
		}
	}
	return true
}

// recallTrace is the safe record of one traced recall.
type recallTrace struct {
	// SourceEventIDs are the captured episodes that contain the fact.
	SourceEventIDs []string
	// ClaimIDs are the claims linked to a source episode that state the fact.
	ClaimIDs []string
	// Admitted reports whether a fact claim passes recall's admission gate
	// under the traced options; Exclusion names the gate that refused it.
	Admitted  bool
	Exclusion string
	// Rank is the 1-based position of the best fact claim in the recall, 0
	// when recall did not return one. Outranked counts the other claims
	// above it.
	Rank      int
	Outranked int
	// Cited reports whether the returned fact claim resolves, through its
	// evidence link, to a source episode and an excerpt that holds the fact.
	Cited bool
	// Failed is the first stage that did not hold, empty when all did.
	Failed traceStage
}

// String renders the trace without any source or claim text.
func (t recallTrace) String() string {
	return fmt.Sprintf("failed=%q sources=%d claims=%d admitted=%t exclusion=%q rank=%d outranked=%d cited=%t",
		t.Failed, len(t.SourceEventIDs), len(t.ClaimIDs), t.Admitted, t.Exclusion, t.Rank, t.Outranked, t.Cited)
}

// traceRecall traces fact through m for question under opts. Later stages are
// evaluated only while earlier ones hold.
func traceRecall(ctx context.Context, t *testing.T, m *memory, fact traceFact, question string, opts query.AnswerOptions) recallTrace {
	t.Helper()
	var tr recallTrace

	// Capture: an episode holds the fact.
	events, err := m.conn.Events.ListAll(ctx)
	if err != nil {
		t.Fatalf("trace capture: %v", err)
	}
	for _, ev := range events {
		if fact.in(ev.Content) {
			tr.SourceEventIDs = append(tr.SourceEventIDs, ev.ID)
		}
	}
	if len(tr.SourceEventIDs) == 0 {
		tr.Failed = stageCapture
		return tr
	}

	// Extraction and source link: a claim derived from a source episode
	// states the fact, subject and value together.
	claims, err := m.conn.Claims.ListByEventIDs(ctx, tr.SourceEventIDs)
	if err != nil {
		t.Fatalf("trace extraction: %v", err)
	}
	var factClaims []domain.Claim
	for _, c := range claims {
		if fact.in(c.Text) {
			factClaims = append(factClaims, c)
			tr.ClaimIDs = append(tr.ClaimIDs, c.ID)
		}
	}
	if len(factClaims) == 0 {
		tr.Failed = stageExtraction
		return tr
	}

	// Rank runs before the admission probe: a recall applies retrieval
	// write-backs, and the ranked read must see the brain as written.
	ans, err := m.query.Recall(ctx, query.RecallRequest{Question: question, Options: opts})
	if err != nil {
		t.Fatalf("trace rank: %v", err)
	}
	for i, c := range ans.Claims {
		if slices.Contains(tr.ClaimIDs, c.ID) {
			tr.Rank, tr.Outranked = i+1, i
			break
		}
	}

	// Admission: the engine's own gate decides, restricted to the fact
	// claims so ranking cannot hide the answer. The reason is labelled from
	// the claim when the gate refuses it.
	probe := opts
	probe.AllowedClaimIDs = make(map[string]struct{}, len(tr.ClaimIDs))
	for _, id := range tr.ClaimIDs {
		probe.AllowedClaimIDs[id] = struct{}{}
	}
	admitted, err := m.query.Recall(ctx, query.RecallRequest{Question: question, Options: probe})
	if err != nil {
		t.Fatalf("trace admission: %v", err)
	}
	tr.Admitted = len(admitted.Claims) > 0 || tr.Rank > 0
	if !tr.Admitted {
		tr.Exclusion = exclusionOf(factClaims[0], opts, time.Now().UTC())
		tr.Failed = stageAdmission
		return tr
	}

	if tr.Rank == 0 || tr.Outranked > 0 {
		tr.Failed = stageRank
		return tr
	}

	// Citation: the returned claim links back to a source episode, and the
	// excerpt recall would show carries the fact's wording.
	top := ans.Claims[tr.Rank-1]
	links, err := m.conn.Claims.ListEvidenceByClaimIDs(ctx, []string{top.ID})
	if err != nil {
		t.Fatalf("trace citation: %v", err)
	}
	linked := slices.ContainsFunc(links, func(l domain.ClaimEvidence) bool {
		return slices.Contains(tr.SourceEventIDs, l.EventID)
	})
	results := []Result{{ClaimID: top.ID, Text: top.Text}}
	if err := m.attachExcerpts(ctx, results); err != nil {
		t.Fatalf("trace citation excerpt: %v", err)
	}
	tr.Cited = linked && fact.in(results[0].Excerpt)
	if !tr.Cited {
		tr.Failed = stageCitation
	}
	return tr
}

// exclusionOf labels why admission refused c. It names a reason; the engine's
// gate, not this function, decides admission.
func exclusionOf(c domain.Claim, opts query.AnswerOptions, now time.Time) string {
	switch {
	case c.Status == domain.ClaimStatusDeprecated:
		return "deprecated"
	case c.Durability.IsSessionLocal():
		return "session-local"
	case !opts.Scope.IsEmpty() && !c.Scope.Matches(opts.Scope):
		return "scope"
	case c.IsArchived():
		return "archived"
	case !opts.IncludeHistory && !c.IsValidAt(now):
		return "validity"
	default:
		return "other"
	}
}

// The synthetic fixture: one session records a concrete operational limit as
// a question and its answer, among related distractors that omit it or
// contradict it. Nothing here is real data.
const (
	traceLimitSession = "user: Before we ship, remind me of the rollout rules.\n" +
		"assistant: How many canary rollouts can orders-api run at once?\n" +
		"user: 3 per region.\n" +
		"assistant: The orders-api deploy pipeline was migrated to a new runner pool last quarter.\n"
	traceDistractorSession = "user: And the other services?\n" +
		"assistant: Canary rollouts for the search-api have no concurrency limit.\n" +
		"assistant: We discussed concurrent canary rollouts during the planning meeting.\n"
	traceContradictingNote = "The orders-api deploy pipeline allows 10 concurrent canary rollouts per region."
	// traceUnlabelledNote states the same limit without speaker labels, the
	// shape extraction still cannot keep together.
	traceUnlabelledNote = "How many canary rollouts can orders-api run at once? 3 per region."
)

var traceLimit = traceFact{Terms: []string{"orders-api", "3 per region"}}

func newTraceBrain(t *testing.T, items ...Item) *memory {
	t.Helper()
	mi, err := New(WithStorage("sqlite://"+filepath.Join(t.TempDir(), "trace.db")), WithPassiveMode())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = mi.Close() })
	m := mi.(*memory)
	for _, item := range items {
		if err := m.Remember(context.Background(), item); err != nil {
			t.Fatalf("Remember: %v", err)
		}
	}
	return m
}

func traceItems(limitSession string) []Item {
	items := []Item{
		{Content: traceDistractorSession, Metadata: map[string]string{"session_id": "trace-distractors"}},
		{Content: traceContradictingNote, Metadata: map[string]string{"session_id": "trace-older-note"}},
	}
	if limitSession != "" {
		items = append(items, Item{Content: limitSession, Metadata: map[string]string{"session_id": "trace-limit"}})
	}
	return items
}

// TestRecallTrace_NamesTheFirstFailingStage walks the fixture's limit through
// every stage and checks the trace blames the stage that actually failed.
func TestRecallTrace_NamesTheFirstFailingStage(t *testing.T) {
	ctx := context.Background()
	const (
		literal  = "How many canary rollouts can orders-api run at once?"
		natural  = "orders-api canary rollouts per region"
		lexicalD = "What is the concurrency limit for orders-api canary rollouts?"
	)

	tests := []struct {
		name     string
		brain    func(t *testing.T) *memory
		question string
		opts     query.AnswerOptions
		want     traceStage
		// anyLater accepts want or any later stage, including none failing.
		anyLater bool
		check    func(t *testing.T, tr recallTrace)
	}{
		{
			name:     "source never captured",
			brain:    func(t *testing.T) *memory { return newTraceBrain(t, traceItems("")...) },
			question: natural,
			want:     stageCapture,
		},
		{
			name: "source captured but no claim states the fact",
			brain: func(t *testing.T) *memory {
				return newTraceBrain(t, traceItems(traceUnlabelledNote)...)
			},
			question: natural,
			want:     stageExtraction,
			check: func(t *testing.T, tr recallTrace) {
				if len(tr.SourceEventIDs) != 1 {
					t.Errorf("want the unlabelled note as the one source, got %d", len(tr.SourceEventIDs))
				}
			},
		},
		{
			name:     "claim excluded by scope",
			brain:    func(t *testing.T) *memory { return newTraceBrain(t, traceItems(traceLimitSession)...) },
			question: natural,
			// Captured claims carry no scope, so any scope filter refuses them.
			opts: query.AnswerOptions{Scope: domain.Scope{Service: "orders-api"}},
			want: stageAdmission,
			check: func(t *testing.T, tr recallTrace) {
				if tr.Exclusion != "scope" {
					t.Errorf("exclusion = %q, want scope", tr.Exclusion)
				}
			},
		},
		{
			name: "claim excluded by validity",
			brain: func(t *testing.T) *memory {
				m := newTraceBrain(t, traceItems(traceLimitSession)...)
				expireFactClaims(t, m, traceLimit)
				return m
			},
			question: natural,
			want:     stageAdmission,
			check: func(t *testing.T, tr recallTrace) {
				if tr.Exclusion != "validity" {
					t.Errorf("exclusion = %q, want validity", tr.Exclusion)
				}
			},
		},
		{
			// Pins today's lexical ranker: "limit" is rare in the brain and
			// only the search-api distractor carries it. If ranking work
			// (#605) lifts the fact here, pick a distractor that still wins.
			name:     "source-backed claim ranked below a lexical distractor",
			brain:    func(t *testing.T) *memory { return newTraceBrain(t, traceItems(traceLimitSession)...) },
			question: lexicalD,
			want:     stageRank,
			check: func(t *testing.T, tr recallTrace) {
				if tr.Rank == 0 || tr.Outranked == 0 {
					t.Errorf("want the fact returned below at least one distractor, got rank=%d outranked=%d", tr.Rank, tr.Outranked)
				}
			},
		},
		{
			name:     "every stage holds for the question as asked",
			brain:    func(t *testing.T) *memory { return newTraceBrain(t, traceItems(traceLimitSession)...) },
			question: literal,
			want:     "",
			check: func(t *testing.T, tr recallTrace) {
				if tr.Rank != 1 || !tr.Cited {
					t.Errorf("want the fact first and cited, got rank=%d cited=%t", tr.Rank, tr.Cited)
				}
			},
		},
		{
			// The paraphrase reaches the fact; whether it ranks first is the
			// ranker's business (#605): the contradicting note matches the same
			// words. Only reaching it is pinned, so a ranking change cannot
			// fail this case.
			name:     "a paraphrase reaches the fact",
			brain:    func(t *testing.T) *memory { return newTraceBrain(t, traceItems(traceLimitSession)...) },
			question: natural,
			want:     stageRank,
			anyLater: true,
			check: func(t *testing.T, tr recallTrace) {
				if tr.Rank == 0 {
					t.Errorf("want the fact returned, got %s", tr)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := tt.brain(t)
			tr := traceRecall(ctx, t, m, traceLimit, tt.question, tt.opts)
			t.Logf("trace: %s", tr)
			accepted := tr.Failed == tt.want || (tt.anyLater && reachedStage(tr.Failed, tt.want))
			if !accepted {
				t.Fatalf("failed stage = %q, want %q (%s)", tr.Failed, tt.want, tr)
			}
			if tt.check != nil {
				tt.check(t, tr)
			}
		})
	}
}

// reachedStage reports whether a trace that failed at got got at least as far
// as want. An empty got means every stage held.
func reachedStage(got, want traceStage) bool {
	order := []traceStage{stageCapture, stageExtraction, stageAdmission, stageRank, stageCitation, ""}
	return slices.Index(order, got) >= slices.Index(order, want)
}

// TestRecallTrace_RecordsNoText pins the trace's privacy rule: what it
// records and prints carries ids and stage outcomes, never the fact.
func TestRecallTrace_RecordsNoText(t *testing.T) {
	m := newTraceBrain(t, traceItems(traceLimitSession)...)
	tr := traceRecall(context.Background(), t, m, traceLimit, "orders-api canary rollouts per region", query.AnswerOptions{})
	rendered := fmt.Sprintf("%s %+v", tr, tr)
	for _, leak := range []string{"orders-api", "per region", "canary", "runner pool"} {
		if strings.Contains(rendered, leak) {
			t.Fatalf("trace leaked source text %q: %s", leak, rendered)
		}
	}
}

// expireFactClaims closes the valid time of every claim stating fact, as a
// superseding write would.
func expireFactClaims(t *testing.T, m *memory, fact traceFact) {
	t.Helper()
	ctx := context.Background()
	all, err := m.conn.Claims.ListAll(ctx)
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}
	expired := 0
	for _, c := range all {
		if !fact.in(c.Text) {
			continue
		}
		note := domain.ChangeNote{Reason: "trace fixture: superseded", ChangedBy: domain.SystemUser}
		if err := m.conn.Claims.SetValidity(ctx, c.ID, time.Now().UTC().Add(-time.Hour), note); err != nil {
			t.Fatalf("set validity: %v", err)
		}
		expired++
	}
	if expired == 0 {
		t.Fatal("fixture has no fact claim to expire")
	}
}

package main

import (
	"fmt"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/query"
)

// TestNewRecallOutput_Related pins how an insufficient answer shows the
// beliefs closest to its question (#612, the owner's decision): by default,
// in related, at most maxRelated of them with the total stated, only beliefs
// that share a content term with the question, in rank order, never in the
// evidence fields, and absent from a supported answer.
func TestNewRecallOutput_Related(t *testing.T) {
	var claims []domain.Claim
	coverage := map[string]float64{}
	for i := 1; i <= 8; i++ {
		id := fmt.Sprintf("cl-%d", i)
		claims = append(claims, domain.Claim{ID: id, Text: "Orchid fact " + id})
		coverage[id] = 0.5
	}
	claims = append(claims, domain.Claim{ID: "cl-unrelated", Text: "Something else entirely"})
	coverage["cl-unrelated"] = 0
	ans := domain.Answer{Claims: claims, ClaimTermCoverage: coverage, AnswerText: "the strongest signal is: Orchid fact cl-1",
		Answerability: domain.AnswerabilityInsufficientEvidence}

	out := newRecallOutput(ans, false)
	if out.Related == nil {
		t.Fatal("related missing from an insufficient answer")
	}
	if out.Related.Total != 8 {
		t.Errorf("related.total = %d, want 8 (the unrelated belief shares no term)", out.Related.Total)
	}
	if len(out.Related.Entries) != maxRelated {
		t.Fatalf("related entries = %d, want %d", len(out.Related.Entries), maxRelated)
	}
	for i, e := range out.Related.Entries {
		if e.Belief.ID != fmt.Sprintf("cl-%d", i+1) || e.RetrievalRank != i+1 {
			t.Errorf("entry %d = %s at rank %d, want cl-%d at rank %d", i, e.Belief.ID, e.RetrievalRank, i+1, i+1)
		}
	}
	if len(out.Claims) != 0 || len(out.Citations) != 0 || out.Confidence != 0 {
		t.Errorf("evidence fields not empty: beliefs %d, citations %v, confidence %v", len(out.Claims), out.Citations, out.Confidence)
	}
	if !strings.Contains(out.Answer, "Not enough evidence") || !strings.Contains(out.Answer, "5 of 8") || !strings.Contains(out.Answer, "not evidence") {
		t.Errorf("answer = %q, want it to say not enough evidence, 5 of 8 related, and that they are not evidence", out.Answer)
	}

	none := newRecallOutput(domain.Answer{Claims: []domain.Claim{{ID: "x", Text: "Something else"}},
		ClaimTermCoverage: map[string]float64{"x": 0}, Answerability: domain.AnswerabilityInsufficientEvidence}, false)
	if none.Related == nil || none.Related.Total != 0 || len(none.Related.Entries) != 0 {
		t.Errorf("nothing close: related = %+v, want total 0 and no entries", none.Related)
	}
	if !strings.Contains(none.Answer, "nothing stored is close") {
		t.Errorf("nothing close: answer = %q, want it to say nothing stored is close", none.Answer)
	}

	supported := newRecallOutput(domain.Answer{Claims: claims[:1], SupportingClaimIDs: []string{"cl-1"},
		Answerability: domain.AnswerabilitySupported, AnswerText: "Orchid fact cl-1"}, false)
	if supported.Related != nil {
		t.Errorf("a supported answer carries related: %+v", supported.Related)
	}
}

// TestMergeScopedQuery_InsufficientCarriesRelated: when neither tier is
// supported, the federated answer lists both tiers' related beliefs (the
// leading tier first, no repeated text, at most maxRelated, a text both tiers
// hold counted once),
// says so in its text, and has confidence 0.
func TestMergeScopedQuery_InsufficientCarriesRelated(t *testing.T) {
	tier := func(prefix string, n int, shared string) recallOutput {
		r := &recallRelated{Note: relatedNote, Total: n}
		for i := 1; i <= n; i++ {
			text := fmt.Sprintf("%s belief %d", prefix, i)
			if i == 1 && shared != "" {
				text = shared
			}
			r.Entries = append(r.Entries, relatedEntry{Belief: relatedBelief{ID: fmt.Sprintf("%s-%d", prefix, i), Text: text}, RetrievalRank: i, TermCoverage: 0.5})
			r.keys = append(r.keys, relatedKey(text))
		}
		return recallOutput{Answerability: domain.AnswerabilityInsufficientEvidence, Answer: insufficientAnswer(r), Related: r,
			Claims: []domain.Claim{}, Citations: []string{}}
	}
	out := mergeScopedQuery(tier("repo", 3, "same text"), tier("global", 4, "same text"), query.PrecedenceTenantWins)
	if out.supported() || out.Confidence != 0 || len(out.Claims) != 0 || len(out.Citations) != 0 {
		t.Fatalf("merged insufficient answer carries support: %+v", out)
	}
	if out.Related == nil || out.Related.Total != 6 || len(out.Related.Entries) != maxRelated {
		t.Fatalf("related = %+v, want total 6 (the shared text once) and %d entries", out.Related, maxRelated)
	}
	if out.Related.Entries[0].Belief.ID != "repo-1" {
		t.Errorf("leading tier not first: %s", out.Related.Entries[0].Belief.ID)
	}
	for _, e := range out.Related.Entries {
		if e.Belief.ID == "global-1" {
			t.Error("the global duplicate of a repo text was listed again")
		}
	}
	if !strings.Contains(out.Answer, "5 of 6") || !strings.Contains(out.Answer, "not evidence") {
		t.Errorf("answer = %q", out.Answer)
	}
}

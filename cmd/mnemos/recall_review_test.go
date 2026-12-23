package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/query"
)

// Review of #622, points 2–11. Each test fails on the code the review read.

// confidenceKeys returns the path of every key at any depth of v whose name
// contains "confidence".
func confidenceKeys(v any, path string) []string {
	var out []string
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			p := path + "." + k
			if strings.Contains(strings.ToLower(k), "confidence") {
				out = append(out, p)
			}
			out = append(out, confidenceKeys(child, p)...)
		}
	case []any:
		for i, child := range t {
			out = append(out, confidenceKeys(child, path+"["+strconv.Itoa(i)+"]")...)
		}
	}
	return out
}

// Point 2: a related entry carries no confidence at any depth on the CLI and
// MCP, whose belief used to be the whole domain.Claim.
func TestRelated_CarriesNoConfidenceAtAnyDepth(t *testing.T) {
	out := newRecallOutput(domain.Answer{
		Claims:            []domain.Claim{{ID: "c1", Text: "Orchid fact", Confidence: 0.9, TrustScore: 0.8}},
		ClaimTermCoverage: map[string]float64{"c1": 0.5},
		Answerability:     domain.AnswerabilityInsufficientEvidence,
	}, false)
	raw, err := json.Marshal(out.Related)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if keys := confidenceKeys(v, "related"); len(keys) != 0 {
		t.Errorf("related carries confidence keys %v", keys)
	}
}

// Points 3 and 4: REST describes what it returns. When top_k drops a
// supporting belief, confidence is computed over the cited beliefs that are
// returned, not the engine's figure over all of them; candidate_confidence
// describes the returned candidates and is 0 when there are none.
func TestSearchResponse_ConfidenceDescribesReturnedBeliefs(t *testing.T) {
	now := time.Now().UTC()
	strong := domain.Claim{ID: "c-strong", Text: "Orchid runs in ap-south-2", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive,
		Confidence: 0.95, TrustScore: 0.95, CreatedAt: now, ValidFrom: now}
	weak := domain.Claim{ID: "c-weak", Text: "Orchid runs in ap-south-2, says an old note", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive,
		Confidence: 0.2, TrustScore: 0.2, CreatedAt: now, ValidFrom: now}
	answer := domain.Answer{
		Claims: []domain.Claim{weak, strong}, SupportingClaimIDs: []string{"c-weak", "c-strong"},
		Answerability: domain.AnswerabilitySupported, Confidence: 0.42,
		SupportConfidence: query.ConfidenceOver([]domain.Claim{weak, strong}, nil),
	}
	res := searchResult{req: searchRequest{Query: "Which region does Orchid run in?", TopK: 1, IncludeCandidates: true},
		answer: answer, claims: []domain.Claim{weak}, total: 2}
	got := res.response()
	if want := query.ConfidenceOver([]domain.Claim{weak}, nil); !near(got.Confidence, want) {
		t.Errorf("confidence = %v, want %v over the one cited belief returned (engine: %v)", got.Confidence, want, answer.SupportConfidence)
	}
	if want := query.ConfidenceOver([]domain.Claim{weak}, nil); !near(got.Diagnostics.CandidateConfidence, want) {
		t.Errorf("candidate_confidence = %v, want %v over the returned candidates", got.Diagnostics.CandidateConfidence, want)
	}

	empty := searchResult{req: searchRequest{Query: "q", TopK: 5, IncludeCandidates: true},
		answer: domain.Answer{Answerability: domain.AnswerabilityInsufficientEvidence, Confidence: 0.42}}
	if c := empty.response().Diagnostics.CandidateConfidence; c != 0 {
		t.Errorf("candidate_confidence with no candidates = %v, want 0", c)
	}
}

// near compares confidences computed at slightly different instants: the
// freshness term moves in the 12th decimal place between two calls.
func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// Point 5: --human --include-candidates lists the candidates on a supported
// answer too, and marks which listed beliefs are cited.
func TestHumanAnswer_SupportedShowsCandidatesAndMarksCited(t *testing.T) {
	answer := domain.Answer{
		Claims: []domain.Claim{
			{ID: "c-src", Text: "Orchid runs in the ap-south-2 region"},
			{ID: "c-ctx", Text: "The Orchid runbook covers failover"},
		},
		SupportingClaimIDs: []string{"c-src"},
		ClaimTermCoverage:  map[string]float64{"c-src": 1, "c-ctx": 0.5},
		Answerability:      domain.AnswerabilitySupported, AnswerText: "Orchid runs in the ap-south-2 region",
	}
	out := captureStdout(t, func() { printHumanReadableAnswer("Which region does Orchid run in?", answer, true) })
	if !strings.Contains(out, "Candidates (not evidence") {
		t.Errorf("supported answer with --include-candidates lists no candidates:\n%s", out)
	}
	var srcLine, ctxLine string
	for _, l := range strings.Split(out, "\n") {
		if tl := strings.TrimSpace(l); tl == "" || tl[0] < '0' || tl[0] > '9' {
			continue // only the numbered belief list, not the answer text
		}
		if strings.Contains(l, "ap-south-2 region") && srcLine == "" {
			srcLine = l
		}
		if strings.Contains(l, "runbook covers failover") && ctxLine == "" {
			ctxLine = l
		}
	}
	if !strings.Contains(srcLine, "[cited]") {
		t.Errorf("cited belief not marked: %q", srcLine)
	}
	if strings.Contains(ctxLine, "[cited]") {
		t.Errorf("uncited belief marked as cited: %q", ctxLine)
	}
}

// Point 6: query_knowledge and recall_at_time say that the closest beliefs
// come under related and are not evidence.
func TestRecallToolDescriptions_NameRelated(t *testing.T) {
	descs := toolDescriptions(t, "mcp.go")
	for _, tool := range []string{"query_knowledge", "recall_at_time"} {
		d, ok := descs[tool]
		if !ok {
			t.Fatalf("no description found for %s", tool)
		}
		if !strings.Contains(d, "related") || !strings.Contains(d, "not evidence") {
			t.Errorf("%s description does not say the closest beliefs come under related and are not evidence: %q", tool, d)
		}
	}
}

// toolDescriptions reads srv.Tool("name")...Description("…") chains from file.
func toolDescriptions(t *testing.T, file string) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Description" || len(call.Args) != 1 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok {
			return true
		}
		desc, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		for x := sel.X; x != nil; {
			inner, ok := x.(*ast.CallExpr)
			if !ok {
				break
			}
			if s, ok := inner.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Tool" && len(inner.Args) == 1 {
				if name, ok := inner.Args[0].(*ast.BasicLit); ok {
					if n, err := strconv.Unquote(name.Value); err == nil {
						out[n] = desc
					}
				}
				break
			}
			if s, ok := inner.Fun.(*ast.SelectorExpr); ok {
				x = s.X
			} else {
				break
			}
		}
		return true
	})
	return out
}

// Points 7, 8 and 11: the merged diagnostics keep both tiers' dissonances and
// take candidate_confidence from a tier that has candidates; an id both tiers
// cite is cited once.
func TestMergeScopedQuery_DiagnosticsAndCitations(t *testing.T) {
	rel := func(id, from, to string) domain.Relationship {
		return domain.Relationship{ID: id, Type: domain.RelationshipTypeContradicts, FromClaimID: from, ToClaimID: to}
	}
	repo := recallOutput{Answerability: domain.AnswerabilitySupported, Answer: "repo answer",
		Claims: []domain.Claim{{ID: "shared", Text: "shared fact"}}, Citations: []string{"shared"},
		Diagnostics: &recallDiagnostics{Candidates: []recallCandidate{}, CandidateConfidence: 0.9,
			Dissonances: []domain.Relationship{rel("d-repo", "a", "b")}}}
	global := recallOutput{Answerability: domain.AnswerabilitySupported, Answer: "global answer",
		Claims: []domain.Claim{{ID: "shared", Text: "shared fact, global wording"}}, Citations: []string{"shared"},
		Diagnostics: &recallDiagnostics{Candidates: []recallCandidate{{Belief: domain.Claim{ID: "g"}, Rank: 1}}, CandidateConfidence: 0.3,
			Dissonances: []domain.Relationship{rel("d-global", "c", "d")}}}
	out := mergeScopedQuery(repo, global, query.PrecedenceTenantWins)
	if n := strings.Count(strings.Join(out.Citations, ","), "shared"); n != 1 {
		t.Errorf("citations = %v, want shared cited once", out.Citations)
	}
	if out.Diagnostics == nil || len(out.Diagnostics.Dissonances) != 2 {
		t.Fatalf("merged diagnostics dissonances = %+v, want both tiers'", out.Diagnostics)
	}
	if out.Diagnostics.CandidateConfidence != 0.3 {
		t.Errorf("candidate_confidence = %v, want 0.3 from the tier that has candidates", out.Diagnostics.CandidateConfidence)
	}
}

// Points 9 and 10: related.total counts a text both tiers hold once, so the
// "N of M" sentence is right, and every entry names its tier, so equal
// per-tier ranks are not ambiguous.
func TestMergeScopedQuery_RelatedTotalAndTier(t *testing.T) {
	tier := func(prefix string, texts ...string) recallOutput {
		var claims []domain.Claim
		cov := map[string]float64{}
		for i, text := range texts {
			id := prefix + "-" + strconv.Itoa(i+1)
			claims = append(claims, domain.Claim{ID: id, Text: text})
			cov[id] = 0.5
		}
		return newRecallOutput(domain.Answer{Claims: claims, ClaimTermCoverage: cov, Answerability: domain.AnswerabilityInsufficientEvidence}, false)
	}
	repo := tier("repo", "same text", "repo only")
	global := tier("global", "Same text", "global only")
	out := mergeScopedQuery(repo, global, query.PrecedenceTenantWins)
	if out.Related == nil || out.Related.Total != 3 {
		t.Fatalf("related total = %+v, want 3: a text both tiers hold counts once", out.Related)
	}
	if !strings.Contains(out.Answer, "3 of 3") {
		t.Errorf("answer = %q, want \"3 of 3\"", out.Answer)
	}
	for _, e := range out.Related.Entries {
		want := "repo"
		if strings.HasPrefix(e.Belief.ID, "global") {
			want = "global"
		}
		if e.Tier != want {
			t.Errorf("entry %s tier = %q, want %q", e.Belief.ID, e.Tier, want)
		}
	}
}

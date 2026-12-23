package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/auth"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

// The recall answerability contract (#612) on every transport that projects
// it: CLI JSON, MCP query_knowledge and REST /v1/search (GET and POST). The
// fixture is synthetic: Orchid and Juno are invented.
//
// Each surface is read back as raw JSON, so "empty" is asserted as a client
// sees it — an empty list, not a missing or null field.

var answerabilitySurfaceFixture = []struct{ id, text string }{
	{"cl-orchid-region", "Orchid runs in the ap-south-2 region"},
	{"cl-orchid-runbook", "The Orchid region runbook covers Orchid failover drills"},
	{"cl-orchid-console-docs", "The Orchid docs explain who reviews changes to the Orchid admin console"},
	{"cl-orchid-logs", "Orchid writes structured audit logs"},
}

const (
	answerableQuestion = "Which region does Orchid run in?"
	answerableSource   = "cl-orchid-region"
)

// unsupportedQuestions are lexical-distractor negatives plus an unknown
// subject. distractor names a belief that must be retrieved as a candidate,
// or the case proves nothing.
var unsupportedQuestions = []struct{ question, distractor string }{
	{"Who owns the Orchid admin console?", "cl-orchid-console-docs"},
	{"Where does Orchid ship its audit logs?", "cl-orchid-logs"},
	{"Who maintains the Juno scheduler?", ""},
}

func seedAnswerabilityBrain(t *testing.T) (*store.Conn, string) {
	t.Helper()
	for _, env := range []string{"MNEMOS_EMBED_PROVIDER", "MNEMOS_LLM_PROVIDER", "MNEMOS_URL"} {
		t.Setenv(env, "")
	}
	for _, env := range []string{"MNEMOS_HEBBIAN", "MNEMOS_RECONSOLIDATE", "MNEMOS_INHIBIT"} {
		t.Setenv(env, "off")
	}
	t.Chdir(t.TempDir()) // no repo brain to federate
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "answerability.db")
	t.Setenv("MNEMOS_DB_URL", dsn)
	ctx := context.Background()
	conn, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	now := time.Now().UTC()
	for _, f := range answerabilitySurfaceFixture {
		if err := conn.Events.Append(ctx, domain.Event{
			ID: "ev-" + f.id, RunID: "answerability", SchemaVersion: "v1", SourceInputID: "answerability",
			Content: f.text, Timestamp: now, IngestedAt: now,
		}); err != nil {
			t.Fatalf("event %s: %v", f.id, err)
		}
		if err := conn.Claims.Upsert(ctx, []domain.Claim{{
			ID: f.id, Text: f.text, Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive,
			Confidence: 0.8, TrustScore: 0.8, CreatedAt: now, ValidFrom: now.Add(-time.Hour),
		}}); err != nil {
			t.Fatalf("claim %s: %v", f.id, err)
		}
		if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: f.id, EventID: "ev-" + f.id}}); err != nil {
			t.Fatalf("evidence %s: %v", f.id, err)
		}
	}
	return conn, dsn
}

// recallSurface asks question on one transport and returns its JSON body.
type recallSurface func(t *testing.T, question string, candidates bool) map[string]any

func answerabilitySurfaces(srvURL string) map[string]recallSurface {
	asJSON := func(t *testing.T, v any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return out
	}
	readBody := func(t *testing.T, resp *http.Response) map[string]any {
		t.Helper()
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}
	return map[string]recallSurface{
		"cli": func(t *testing.T, question string, candidates bool) map[string]any {
			args := []string{question}
			if candidates {
				args = append([]string{"--include-candidates"}, args...)
			}
			var runErr error
			out := captureStdout(t, func() { runErr = runQuery(args, Flags{}) })
			if runErr != nil {
				t.Fatalf("cli: %v", runErr)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(out), &body); err != nil {
				t.Fatalf("cli output: %v\n%s", err, out)
			}
			return body
		},
		"mcp query_knowledge": func(t *testing.T, question string, candidates bool) map[string]any {
			got, err := mcpRunQueryScoped(context.Background(), mcpQueryInput{Question: question, IncludeCandidates: candidates})
			if err != nil {
				t.Fatalf("query_knowledge: %v", err)
			}
			return asJSON(t, got)
		},
		"rest GET /v1/search": func(t *testing.T, question string, candidates bool) map[string]any {
			q := url.Values{"query": {question}}
			if candidates {
				q.Set("include_candidates", "true")
			}
			resp, err := http.Get(srvURL + "/v1/search?" + q.Encode())
			if err != nil {
				t.Fatalf("rest: %v", err)
			}
			return readBody(t, resp)
		},
		"rest POST /v1/search": func(t *testing.T, question string, candidates bool) map[string]any {
			raw, _ := json.Marshal(searchRequest{Query: question, IncludeCandidates: candidates})
			req, _ := http.NewRequest(http.MethodPost, srvURL+"/v1/search", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+readToken(t))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("rest: %v", err)
			}
			return readBody(t, resp)
		},
	}
}

func TestRecallAnswerability_EverySurface(t *testing.T) {
	conn, _ := seedAnswerabilityBrain(t)
	srv := httptest.NewServer(newServerMux(conn))
	defer srv.Close()

	for name, ask := range answerabilitySurfaces(srv.URL) {
		t.Run(name, func(t *testing.T) {
			for _, uq := range unsupportedQuestions {
				body := ask(t, uq.question, false)
				assertInsufficient(t, uq.question, body)
				if _, ok := body["diagnostics"]; ok {
					t.Errorf("%q: diagnostics returned without being requested", uq.question)
				}
				// The owner's decision on #612: the closest beliefs come by
				// default, in their own field, marked as not evidence.
				rel := relatedBlock(t, uq.question, body)
				if uq.distractor != "" {
					if !slices.Contains(rel.ids, uq.distractor) {
						t.Errorf("%q: distractor %s not among related %v", uq.question, uq.distractor, rel.ids)
					}
				} else if rel.total != 0 || len(rel.ids) != 0 {
					t.Errorf("%q: nothing stored is about the question, yet related = %v (total %d)", uq.question, rel.ids, rel.total)
				}
				if answer, present := body["answer"]; present {
					text, _ := answer.(string)
					if !strings.Contains(text, "not enough evidence") && !strings.Contains(text, "Not enough evidence") {
						t.Errorf("%q: answer %q does not say there is not enough evidence", uq.question, text)
					}
					if uq.distractor != "" && !strings.Contains(text, "not evidence") {
						t.Errorf("%q: answer %q does not say the related beliefs are not evidence", uq.question, text)
					}
					if uq.distractor == "" && !strings.Contains(text, "nothing stored is close") {
						t.Errorf("%q: answer %q does not say nothing is close", uq.question, text)
					}
				}

				diag := ask(t, uq.question, true)
				assertInsufficient(t, uq.question, diag)
				cands := diagnosticCandidates(t, diag)
				for _, c := range cands {
					if c.supports {
						t.Errorf("%q: candidate %s marked as supporting an unsupported answer", uq.question, c.id)
					}
					if c.termCoverage >= 1 {
						t.Errorf("%q: candidate %s has full term coverage %v", uq.question, c.id, c.termCoverage)
					}
				}
				if uq.distractor != "" && !slices.ContainsFunc(cands, func(c candidate) bool { return c.id == uq.distractor }) {
					t.Errorf("%q: distractor %s not among candidates %v; the case proves nothing", uq.question, uq.distractor, cands)
				}
			}

			body := ask(t, answerableQuestion, false)
			if body["answerability"] != string(domain.AnswerabilitySupported) {
				t.Fatalf("control: answerability = %v, want supported", body["answerability"])
			}
			if got := stringList(t, body, "citations"); !slices.Equal(got, []string{answerableSource}) {
				t.Errorf("control: citations = %v, want exactly [%s]", got, answerableSource)
			}
			if !slices.Contains(beliefIDs(t, body), answerableSource) {
				t.Errorf("control: beliefs %v do not include the source %s", beliefIDs(t, body), answerableSource)
			}
			if c, _ := body["confidence"].(float64); c <= 0 {
				t.Errorf("control: confidence = %v, want > 0", body["confidence"])
			}
			if _, present := body["related"]; present {
				t.Errorf("control: a supported answer carries related %v", body["related"])
			}
		})
	}
}

// assertInsufficient checks that nothing in body can be read as support.
func assertInsufficient(t *testing.T, question string, body map[string]any) {
	t.Helper()
	if body["answerability"] != string(domain.AnswerabilityInsufficientEvidence) {
		t.Errorf("%q: answerability = %v, want insufficient_evidence", question, body["answerability"])
	}
	for _, field := range []string{"beliefs", "citations", "dissonances"} {
		list, ok := body[field].([]any)
		if !ok || len(list) != 0 {
			t.Errorf("%q: %s = %v, want an empty list", question, field, body[field])
		}
	}
	if tl, present := body["timeline"]; present {
		if list, ok := tl.([]any); !ok || len(list) != 0 {
			t.Errorf("%q: timeline = %v, want an empty list", question, tl)
		}
	}
	if body["confidence"] != 0.0 {
		t.Errorf("%q: confidence = %v, want 0", question, body["confidence"])
	}
	if total, present := body["total"]; present && total != 0.0 {
		t.Errorf("%q: total = %v, want 0", question, total)
	}
}

// related is the related block of an insufficient answer, as a client reads it.
type related struct {
	total int
	ids   []string
}

// relatedBlock reads body's related block and checks its contract: present on
// an insufficient answer without being asked for, a note saying it is not
// evidence, at most maxRelated entries out of total, each named by its
// retrieval rank and term coverage and never by a confidence, and none of
// them in beliefs or citations.
func relatedBlock(t *testing.T, question string, body map[string]any) related {
	t.Helper()
	block, ok := body["related"].(map[string]any)
	if !ok {
		t.Fatalf("%q: related missing from an insufficient answer: %v", question, body)
	}
	note, _ := block["note"].(string)
	if !strings.Contains(note, "not evidence") {
		t.Errorf("%q: related.note = %q, want it to say the entries are not evidence", question, note)
	}
	total, ok := block["total"].(float64)
	if !ok {
		t.Fatalf("%q: related.total missing: %v", question, block)
	}
	entries, ok := block["entries"].([]any)
	if !ok {
		t.Fatalf("%q: related.entries is not a list: %v", question, block)
	}
	if len(entries) > maxRelated || float64(len(entries)) > total {
		t.Errorf("%q: %d related entries of total %v, want at most %d and at most total", question, len(entries), total, maxRelated)
	}
	if keys := confidenceKeys(block, "related"); len(keys) != 0 {
		t.Errorf("%q: related carries confidence keys %v", question, keys)
	}
	out := related{total: int(total)}
	for _, raw := range entries {
		m := raw.(map[string]any)
		id, _ := m["id"].(string) // REST flattens the belief
		if b, ok := m["belief"].(map[string]any); ok {
			id = beliefID(b)
		}
		if _, ok := m["retrieval_rank"].(float64); !ok {
			t.Errorf("%q: related entry %s has no retrieval_rank: %v", question, id, m)
		}
		if _, ok := m["term_coverage"].(float64); !ok {
			t.Errorf("%q: related entry %s has no term_coverage: %v", question, id, m)
		}
		out.ids = append(out.ids, id)
	}
	evidence := append(beliefIDs(t, body), stringList(t, body, "citations")...)
	for _, id := range out.ids {
		if slices.Contains(evidence, id) {
			t.Errorf("%q: related belief %s appears in beliefs or citations", question, id)
		}
	}
	return out
}

type candidate struct {
	id           string
	supports     bool
	termCoverage float64
}

func diagnosticCandidates(t *testing.T, body map[string]any) []candidate {
	t.Helper()
	diag, ok := body["diagnostics"].(map[string]any)
	if !ok {
		t.Fatalf("diagnostics missing: %v", body)
	}
	if _, ok := diag["candidate_confidence"].(float64); !ok {
		t.Errorf("diagnostics.candidate_confidence missing: %v", diag)
	}
	list, ok := diag["candidates"].([]any)
	if !ok {
		t.Fatalf("diagnostics.candidates is not a list: %v", diag)
	}
	out := make([]candidate, 0, len(list))
	for _, raw := range list {
		m := raw.(map[string]any)
		id, _ := m["id"].(string) // REST flattens the belief
		if b, ok := m["belief"].(map[string]any); ok {
			id = beliefID(b)
		}
		supports, _ := m["supports"].(bool)
		cov, _ := m["term_coverage"].(float64)
		out = append(out, candidate{id: id, supports: supports, termCoverage: cov})
	}
	return out
}

func stringList(t *testing.T, body map[string]any, field string) []string {
	t.Helper()
	list, ok := body[field].([]any)
	if !ok {
		t.Fatalf("%s is not a list: %v", field, body[field])
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, v.(string))
	}
	return out
}

func beliefIDs(t *testing.T, body map[string]any) []string {
	t.Helper()
	list, _ := body["beliefs"].([]any)
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, beliefID(v.(map[string]any)))
	}
	return out
}

// beliefID reads a belief's ID from either wire shape: REST's DTO ("id") or
// the full domain.Claim that CLI and MCP serialise ("ID").
func beliefID(b map[string]any) string {
	if id, ok := b["id"].(string); ok {
		return id
	}
	id, _ := b["ID"].(string)
	return id
}

// readToken mints a token for the REST POST read, which the test mux
// authenticates.
func readToken(t *testing.T) string {
	t.Helper()
	secret, err := loadJWTSecret()
	if err != nil {
		t.Fatalf("jwt secret: %v", err)
	}
	tok, _, err := auth.NewIssuer(secret).IssueAgentTokenWithScopes("agt_answerability", nil, time.Hour)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	return tok
}

// A backend failure must surface as a failure on every transport — an MCP
// error, an HTTP 5xx, a CLI error — never as an insufficient_evidence body.
func TestRecallAnswerability_BackendFailureIsDistinct(t *testing.T) {
	conn, _ := seedAnswerabilityBrain(t)
	srv := httptest.NewServer(newServerMux(conn))
	defer srv.Close()
	_ = conn.Close() // the backend goes away under a live server

	resp, err := http.Get(srv.URL + "/v1/search?" + url.Values{"query": {answerableQuestion}}.Encode())
	if err != nil {
		t.Fatalf("rest: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 500 {
		t.Errorf("rest: status %d on a closed backend, want 5xx", resp.StatusCode)
	}

	// An unreachable store for the per-request surfaces.
	t.Setenv("MNEMOS_DB_URL", "postgres://127.0.0.1:1/none?connect_timeout=1")
	if out, err := mcpRunQueryScoped(context.Background(), mcpQueryInput{Question: answerableQuestion}); err == nil {
		t.Errorf("mcp: succeeded with answerability %q on an unreachable store, want an error", out.Answerability)
	}
	var runErr error
	_ = captureStdout(t, func() { runErr = runQuery([]string{answerableQuestion}, Flags{}) })
	if runErr == nil {
		t.Error("cli: succeeded on an unreachable store, want an error")
	}
}

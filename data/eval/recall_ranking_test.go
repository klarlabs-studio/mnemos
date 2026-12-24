package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/embedding"
	"go.klarlabs.de/mnemos/internal/llm"
	"go.klarlabs.de/mnemos/internal/store"
	"go.klarlabs.de/mnemos/providers"
	"gopkg.in/yaml.v3"
)

// Recall ranking baseline (#605). See recall_ranking.yaml for what the suite
// measures and why retrieval.yaml cannot.
//
// The harness measures; it does not gate. The only failures are an invalid
// harness: a case naming a claim the corpus lacks, a write that did not land,
// or two measurements of the same untouched brain disagreeing. Scores are
// logged and, with MNEMOS_RECALL_EVAL_REPORT=<path>, written as JSON.
//
// Arms:
//
//	lexical  no embedder: the ranking an agent gets from a brain without an
//	         embedding provider. Deterministic; runs in `make test`.
//	ollama   a real local embedding model, opt-in with
//	         MNEMOS_RECALL_EVAL_OLLAMA_EMBED=<model> (and optionally
//	         MNEMOS_RECALL_EVAL_OLLAMA_URL). Only the synthetic corpus is sent.
//
// Every question is asked of its own copy of the seeded brain, because recall
// writes back (Hebbian strengthening, reconsolidation): asking thirty questions
// of one brain would let the earlier ones rank the later ones.

type rankClaim struct {
	ID   string `yaml:"id"`
	Type string `yaml:"type"`
	Text string `yaml:"text"`
}

type rankCase struct {
	ID          string   `yaml:"id"`
	Family      string   `yaml:"family"`
	Query       string   `yaml:"query"`
	Gold        []string `yaml:"gold"`
	Distractors []string `yaml:"distractors"`
}

type rankCorpus struct {
	Claims         []rankClaim `yaml:"claims"`
	Cases          []rankCase  `yaml:"cases"`
	Contradictions [][]string  `yaml:"contradictions"`
}

// caseOutcome is one question's measurement, in corpus ids.
type caseOutcome struct {
	ID          string   `json:"id"`
	Family      string   `json:"family"`
	Query       string   `json:"query"`
	Answerable  bool     `json:"answerable"`
	Ranked      []string `json:"ranked"`    // corpus ids in recall order; "?" for a claim not in the corpus
	GoldRank    int      `json:"gold_rank"` // best 1-based rank of any gold claim; 0 = not returned
	Top1        string   `json:"top1"`
	Top1Kind    string   `json:"top1_kind"` // gold | distractor | other | none
	Sufficient  bool     `json:"sufficient"`
	SuffConf    float64  `json:"sufficiency_confidence"`
	BothSidesK5 *bool    `json:"both_sides_in_top5,omitempty"` // contradiction cases only
}

type armSummary struct {
	Arm                  string        `json:"arm"`
	Answerable           int           `json:"answerable"`
	Top1                 int           `json:"top1"`
	RecallAt3            int           `json:"recall_at_3"`
	RecallAt5            int           `json:"recall_at_5"`
	MRR                  float64       `json:"mrr"`
	Missed               int           `json:"missed"`
	DistractorFirst      int           `json:"distractor_first"`
	SufficientAnswerable int           `json:"sufficient_on_answerable"`
	Unanswerable         int           `json:"unanswerable"`
	SufficientUnanswer   int           `json:"sufficient_on_unanswerable"`
	ContradictionPairs   int           `json:"contradiction_pairs"`
	ContradictionEdges   int           `json:"contradiction_edges_recorded"`
	ContradictionCases   int           `json:"contradiction_cases"`
	BothSidesSurfaced    int           `json:"both_sides_surfaced_top5"`
	Cases                []caseOutcome `json:"cases"`
}

// devRankSuite is the dev suite; heldOutRankSuite is held out (#621, #605)
// and scored only by TestRecallRankingHeldOut, which runs only when
// MNEMOS_EVAL_HELDOUT=1. See docs/notes/recall-621-605-preregistration.md.
const (
	devRankSuite     = "recall_ranking.yaml"
	heldOutRankSuite = "heldout/recall_answerability.yaml"
)

func loadRankCorpus(t *testing.T, file string) rankCorpus {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(file))
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	var c rankCorpus
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	known := make(map[string]bool, len(c.Claims))
	for _, cl := range c.Claims {
		if known[cl.ID] {
			t.Fatalf("duplicate claim id %q", cl.ID)
		}
		known[cl.ID] = true
	}
	for _, cs := range c.Cases {
		for _, id := range append(append([]string{}, cs.Gold...), cs.Distractors...) {
			if !known[id] {
				t.Fatalf("case %s names unknown claim %q", cs.ID, id)
			}
		}
	}
	for _, p := range c.Contradictions {
		if len(p) != 2 || !known[p[0]] || !known[p[1]] {
			t.Fatalf("contradiction pair %v must name two known claims", p)
		}
	}
	return c
}

// ollamaEmbedder adapts the internal embedding client to the public
// providers.Embedder the library accepts.
type ollamaEmbedder struct {
	client embedding.Client
	model  string
}

func (e ollamaEmbedder) Embed(ctx context.Context, in providers.EmbedInput) (providers.EmbedOutput, error) {
	vecs, err := e.client.Embed(ctx, in.Texts)
	if err != nil {
		return providers.EmbedOutput{}, err
	}
	return providers.EmbedOutput{Vectors: vecs, Model: e.model}, nil
}

func (e ollamaEmbedder) ModelID() string { return "ollama/" + e.model }

type rankArm struct {
	name string
	opts []mnemos.Option
}

func rankArms(t *testing.T) []rankArm {
	arms := []rankArm{{name: "lexical"}}
	model := strings.TrimSpace(os.Getenv("MNEMOS_RECALL_EVAL_OLLAMA_EMBED"))
	if model == "" {
		return arms
	}
	base := os.Getenv("MNEMOS_RECALL_EVAL_OLLAMA_URL")
	if base == "" {
		base = llm.DefaultBaseURL(llm.ProviderOllama)
	}
	client, err := embedding.NewClient(embedding.Config{Provider: llm.ProviderOllama, Model: model, BaseURL: base})
	if err != nil {
		t.Fatalf("ollama embedder: %v", err)
	}
	return append(arms, rankArm{
		name: "ollama:" + model,
		opts: []mnemos.Option{mnemos.WithSharedProvider(nil, ollamaEmbedder{client: client, model: model})},
	})
}

func newRankMemory(t *testing.T, dsn string, arm rankArm) mnemos.Memory {
	t.Helper()
	opts := append([]mnemos.Option{mnemos.WithStorage(dsn), mnemos.WithActor("recall-eval")}, arm.opts...)
	mem, err := mnemos.New(opts...)
	if err != nil {
		t.Fatalf("[%s] open memory: %v", arm.name, err)
	}
	return mem
}

// seedRankBrain writes the corpus through the public write path: an episode
// per claim, the claim linked to it as evidence, so relating, trust scoring and
// (with an embedder) embedding all run as they do for a real write. Close
// drains the background embeds before the file is copied.
func seedRankBrain(t *testing.T, dsn string, arm rankArm, corpus rankCorpus) map[string]string {
	t.Helper()
	ctx := context.Background()
	mem := newRankMemory(t, dsn, arm)
	base := time.Now().UTC().Add(-time.Duration(len(corpus.Claims)) * time.Minute)
	toCorpus := make(map[string]string, len(corpus.Claims))
	for i, cl := range corpus.Claims {
		evID := "ev_" + cl.ID
		if err := mem.RememberEvent(ctx, mnemos.Event{
			ID: evID, At: base.Add(time.Duration(i) * time.Minute), Type: "note", Content: cl.Text,
		}); err != nil {
			t.Fatalf("[%s] remember event %s: %v", arm.name, evID, err)
		}
		got, err := mem.RememberClaimDetailed(ctx, mnemos.ClaimItem{
			Text: cl.Text, Type: cl.Type, Confidence: 0.9, EventIDs: []string{evID},
		})
		if err != nil {
			t.Fatalf("[%s] remember claim %s: %v", arm.name, cl.ID, err)
		}
		if got.Known {
			t.Fatalf("[%s] claim %s folded onto %s; corpus claims must be distinct", arm.name, cl.ID, got.ID)
		}
		toCorpus[got.ID] = cl.ID
	}
	if err := mem.Close(); err != nil {
		t.Fatalf("[%s] close seeded memory: %v", arm.name, err)
	}
	return toCorpus
}

// copyBrain copies a closed SQLite brain (and any WAL sidecars) to dst.
func copyBrain(t *testing.T, src, dst string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		in, err := os.Open(src + suffix)
		if os.IsNotExist(err) && suffix != "" {
			continue
		}
		if err != nil {
			t.Fatalf("copy brain: %v", err)
		}
		out, err := os.Create(dst + suffix)
		if err != nil {
			_ = in.Close()
			t.Fatalf("copy brain: %v", err)
		}
		_, err = io.Copy(out, in)
		_ = in.Close()
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatalf("copy brain: %v", err)
		}
	}
}

func measureCase(t *testing.T, dir, seed string, arm rankArm, cs rankCase, toCorpus map[string]string, copyN int) caseOutcome {
	t.Helper()
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.db", cs.ID, copyN))
	copyBrain(t, seed, path)
	mem := newRankMemory(t, "sqlite://"+path, arm)
	defer func() { _ = mem.Close() }()

	res, suf, err := mem.RecallWithSufficiency(context.Background(), mnemos.Query{Text: cs.Query})
	if err != nil {
		t.Fatalf("[%s] %s recall: %v", arm.name, cs.ID, err)
	}
	out := caseOutcome{
		ID: cs.ID, Family: cs.Family, Query: cs.Query, Answerable: len(cs.Gold) > 0,
		Sufficient: suf.Sufficient, SuffConf: suf.Confidence, Top1Kind: "none",
	}
	rankByID := map[string]int{}
	for i, r := range res {
		id, ok := toCorpus[r.ClaimID]
		if !ok {
			id = "?"
		}
		out.Ranked = append(out.Ranked, id)
		if _, seen := rankByID[id]; !seen {
			rankByID[id] = i + 1
		}
	}
	for _, g := range cs.Gold {
		if r := rankByID[g]; r > 0 && (out.GoldRank == 0 || r < out.GoldRank) {
			out.GoldRank = r
		}
	}
	if len(out.Ranked) > 0 {
		out.Top1 = out.Ranked[0]
		switch {
		case contains(cs.Gold, out.Top1):
			out.Top1Kind = "gold"
		case contains(cs.Distractors, out.Top1):
			out.Top1Kind = "distractor"
		default:
			out.Top1Kind = "other"
		}
	}
	if cs.Family == "contradiction" {
		both := true
		for _, g := range cs.Gold {
			if r := rankByID[g]; r == 0 || r > 5 {
				both = false
			}
		}
		out.BothSidesK5 = &both
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// contradictionEdges counts the corpus pairs the write path linked with a
// contradicts edge, in either direction.
func contradictionEdges(t *testing.T, dsn string, corpus rankCorpus, toCorpus map[string]string) int {
	t.Helper()
	ctx := context.Background()
	conn, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open seeded store: %v", err)
	}
	defer func() { _ = conn.Close() }()
	toStore := make(map[string]string, len(toCorpus))
	for sid, cid := range toCorpus {
		toStore[cid] = sid
	}
	n := 0
	for _, p := range corpus.Contradictions {
		a, b := toStore[p[0]], toStore[p[1]]
		rels, err := conn.Relationships.ListByClaim(ctx, a)
		if err != nil {
			t.Fatalf("list relationships: %v", err)
		}
		for _, r := range rels {
			if r.Type == domain.RelationshipTypeContradicts &&
				((r.FromClaimID == a && r.ToClaimID == b) || (r.FromClaimID == b && r.ToClaimID == a)) {
				n++
				break
			}
		}
	}
	return n
}

func summarizeArm(name string, outcomes []caseOutcome, pairs, edges int) armSummary {
	s := armSummary{Arm: name, Cases: outcomes, ContradictionPairs: pairs, ContradictionEdges: edges}
	for _, o := range outcomes {
		if o.BothSidesK5 != nil {
			s.ContradictionCases++
			if *o.BothSidesK5 {
				s.BothSidesSurfaced++
			}
		}
		if !o.Answerable {
			s.Unanswerable++
			if o.Sufficient {
				s.SufficientUnanswer++
			}
			continue
		}
		s.Answerable++
		if o.Sufficient {
			s.SufficientAnswerable++
		}
		switch r := o.GoldRank; {
		case r == 0:
			s.Missed++
		default:
			s.MRR += 1 / float64(r)
			if r == 1 {
				s.Top1++
			}
			if r <= 3 {
				s.RecallAt3++
			}
			if r <= 5 {
				s.RecallAt5++
			}
		}
		if o.Top1Kind == "distractor" {
			s.DistractorFirst++
		}
	}
	if s.Answerable > 0 {
		s.MRR /= float64(s.Answerable)
	}
	return s
}

func logArm(t *testing.T, s armSummary) {
	t.Helper()
	pct := func(n, d int) string {
		if d == 0 {
			return "n/a"
		}
		return fmt.Sprintf("%d/%d (%.0f%%)", n, d, 100*float64(n)/float64(d))
	}
	t.Logf("=== RECALL RANKING BASELINE (#605) — arm %s ===", s.Arm)
	t.Logf("answerable questions        %d", s.Answerable)
	t.Logf("  top-1                     %s", pct(s.Top1, s.Answerable))
	t.Logf("  recall@3                  %s", pct(s.RecallAt3, s.Answerable))
	t.Logf("  recall@5                  %s", pct(s.RecallAt5, s.Answerable))
	t.Logf("  MRR                       %.3f", s.MRR)
	t.Logf("  gold not returned         %s", pct(s.Missed, s.Answerable))
	t.Logf("  distractor ranked first   %s", pct(s.DistractorFirst, s.Answerable))
	t.Logf("  graded sufficient         %s", pct(s.SufficientAnswerable, s.Answerable))
	t.Logf("unanswerable questions      %d", s.Unanswerable)
	t.Logf("  graded sufficient (false) %s", pct(s.SufficientUnanswer, s.Unanswerable))
	t.Logf("contradiction pairs         %d", s.ContradictionPairs)
	t.Logf("  contradicts edge recorded %s", pct(s.ContradictionEdges, s.ContradictionPairs))
	t.Logf("  both sides in top-5       %s", pct(s.BothSidesSurfaced, s.ContradictionCases))
	t.Logf("per case: id family gold_rank top1(kind) sufficient(conf) ranked")
	for _, o := range s.Cases {
		t.Logf("  %s %-13s %d %s(%s) %v(%.2f) %v", o.ID, o.Family, o.GoldRank, o.Top1, o.Top1Kind, o.Sufficient, o.SuffConf, o.Ranked)
	}
}

func TestRecallRankingBaseline(t *testing.T) {
	runRankingSuite(t, loadRankCorpus(t, devRankSuite))
}

// TestRecallRankingHeldOut scores the held-out family. It is a verdict run:
// skipped unless MNEMOS_EVAL_HELDOUT=1, and run once per arm as the
// pre-registration says, never while designing a change.
func TestRecallRankingHeldOut(t *testing.T) {
	if os.Getenv("MNEMOS_EVAL_HELDOUT") != "1" {
		t.Skip("held out: set MNEMOS_EVAL_HELDOUT=1 only for a verdict run (docs/notes/recall-621-605-preregistration.md)")
	}
	runRankingSuite(t, loadRankCorpus(t, heldOutRankSuite))
}

// The held-out family is checked for shape on every run (parsing only, no
// recall): every case names known claims, ids are unique, and nothing is
// shared with the dev suite, so the two stay independent.
func TestRecallHeldOutFamily_IsWellFormedAndDisjoint(t *testing.T) {
	dev, held := loadRankCorpus(t, devRankSuite), loadRankCorpus(t, heldOutRankSuite)
	devIDs := map[string]bool{}
	for _, c := range dev.Claims {
		devIDs[c.ID] = true
	}
	for _, c := range dev.Cases {
		devIDs[c.ID] = true
	}
	cases := map[string]bool{}
	answerable := 0
	for _, c := range held.Claims {
		if devIDs[c.ID] {
			t.Errorf("held-out claim id %q is also in the dev suite", c.ID)
		}
	}
	for _, c := range held.Cases {
		if devIDs[c.ID] || cases[c.ID] {
			t.Errorf("held-out case id %q is duplicated or in the dev suite", c.ID)
		}
		cases[c.ID] = true
		if len(c.Gold) > 0 {
			answerable++
		}
	}
	if len(held.Cases) != 30 || answerable != 20 {
		t.Errorf("held-out family has %d cases, %d answerable; the pre-registration fixes 30 and 20", len(held.Cases), answerable)
	}
}

func runRankingSuite(t *testing.T, corpus rankCorpus) {
	t.Helper()
	var report []armSummary
	for _, arm := range rankArms(t) {
		dir := t.TempDir()
		seed := filepath.Join(dir, "seed.db")
		dsn := "sqlite://" + seed
		// Belt and braces: nothing in this test may resolve a default DSN.
		t.Setenv("MNEMOS_DB_URL", dsn)

		toCorpus := seedRankBrain(t, dsn, arm, corpus)
		if len(toCorpus) != len(corpus.Claims) {
			t.Fatalf("[%s] seeded %d claims, corpus has %d", arm.name, len(toCorpus), len(corpus.Claims))
		}
		edges := contradictionEdges(t, dsn, corpus, toCorpus)

		outcomes := make([]caseOutcome, 0, len(corpus.Cases))
		for _, cs := range corpus.Cases {
			first := measureCase(t, dir, seed, arm, cs, toCorpus, 1)
			// Noise floor: the same question against a second untouched copy
			// must rank identically, or no difference this suite reports can
			// be attributed to the ranker. Only the deterministic arm is held
			// to it; a remote embedder may legitimately jitter.
			if arm.name == "lexical" {
				second := measureCase(t, dir, seed, arm, cs, toCorpus, 2)
				if strings.Join(first.Ranked, ",") != strings.Join(second.Ranked, ",") {
					t.Fatalf("[%s] %s ranked differently on two untouched copies:\n  %v\n  %v", arm.name, cs.ID, first.Ranked, second.Ranked)
				}
			}
			outcomes = append(outcomes, first)
		}
		sort.SliceStable(outcomes, func(i, j int) bool { return outcomes[i].ID < outcomes[j].ID })
		s := summarizeArm(arm.name, outcomes, len(corpus.Contradictions), edges)
		logArm(t, s)
		report = append(report, s)
	}
	if path := os.Getenv("MNEMOS_RECALL_EVAL_REPORT"); path != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatalf("marshal report: %v", err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("write report: %v", err)
		}
	}
}

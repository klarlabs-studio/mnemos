package query

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

// The answerability verdict measured on the in-repo dev suite,
// data/eval/recall_ranking.yaml (#605, #612): every claim is written into one
// brain, each case is recalled through Engine.Recall, and the verdict and its
// citations are compared with the case's gold.
//
//   - answerable, cited: the verdict is supported and a gold belief is cited.
//   - unanswerable, supported: a case with no gold graded supported.
//
// The verdict is the strict rule (a belief must contain every content term
// of the question). Measured on this suite it cites gold on 16 of 25
// answerable cases, every paraphrase becoming insufficient_evidence, and
// grades none of the 5 unanswerable cases supported. The floors pin both: a
// change that lowers either fails here. This is the dev set. The held-out
// family, data/eval/heldout/recall_answerability.yaml, is scored only by
// TestAnswerability_HeldOut, for a verdict.
const (
	devAnswerableCitedFloor   = 16
	devUnanswerableSupportedC = 0
)

type devSuite struct {
	Claims []struct {
		ID   string `yaml:"id"`
		Text string `yaml:"text"`
	} `yaml:"claims"`
	Cases []struct {
		ID     string   `yaml:"id"`
		Family string   `yaml:"family"`
		Query  string   `yaml:"query"`
		Gold   []string `yaml:"gold"`
	} `yaml:"cases"`
}

// suiteCounts is what one answerability run measured.
type suiteCounts struct {
	Answerable, Cited, Unanswerable, Supported int
	// WrongSupport counts answerable cases graded supported that cite no gold
	// belief: a distractor was accepted as the answer.
	WrongSupport int
	// Insufficient counts answerable cases graded insufficient_evidence, and
	// GoldRelated those among them whose gold is in the related list a user
	// is shown: the first five candidates sharing a term with the question.
	Insufficient, GoldRelated int
	Missed, FalseSupport      []string
	Report                    string
}

func runAnswerabilitySuite(t *testing.T, rel string) suiteCounts {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "data", "eval", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	var suite devSuite
	if err := yaml.Unmarshal(data, &suite); err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	ctx := context.Background()
	conn, err := store.Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "suite.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	now := time.Now().UTC()
	for _, c := range suite.Claims {
		ev := domain.Event{ID: "ev-" + c.ID, RunID: "dev", SchemaVersion: "v1", SourceInputID: "dev",
			Content: c.Text, Timestamp: now, IngestedAt: now}
		if err := conn.Events.Append(ctx, ev); err != nil {
			t.Fatalf("append %s: %v", c.ID, err)
		}
		cl := domain.Claim{ID: c.ID, Text: c.Text, Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive,
			Confidence: 0.8, TrustScore: 0.8, CreatedAt: now, ValidFrom: now.Add(-time.Hour)}
		if err := conn.Claims.Upsert(ctx, []domain.Claim{cl}); err != nil {
			t.Fatalf("upsert %s: %v", c.ID, err)
		}
		if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: c.ID, EventID: ev.ID}}); err != nil {
			t.Fatalf("evidence %s: %v", c.ID, err)
		}
	}
	engine := NewEngine(conn.Events.(eventLister), conn.Claims, conn.Relationships)

	var report strings.Builder
	var n suiteCounts
	for _, cs := range suite.Cases {
		ans, err := engine.Recall(ctx, RecallRequest{Question: cs.Query})
		if err != nil {
			t.Fatalf("%s recall: %v", cs.ID, err)
		}
		citesGold := false
		for _, id := range ans.SupportingClaimIDs {
			if slices.Contains(cs.Gold, id) {
				citesGold = true
			}
		}
		ok := ans.Answerability == domain.AnswerabilitySupported
		if len(cs.Gold) > 0 {
			n.Answerable++
			switch {
			case ok && citesGold:
				n.Cited++
			case ok:
				n.WrongSupport++
				n.Missed = append(n.Missed, cs.ID)
			default:
				n.Insufficient++
				n.Missed = append(n.Missed, cs.ID)
				if goldInRelated(ans, cs.Gold) {
					n.GoldRelated++
				}
			}
		} else {
			n.Unanswerable++
			if ok {
				n.Supported++
				n.FalseSupport = append(n.FalseSupport, cs.ID)
			}
		}
		fmt.Fprintf(&report, "%s %-13s %-21s cites %v\n", cs.ID, cs.Family, ans.Answerability, ans.SupportingClaimIDs)
	}
	fmt.Fprintf(&report, "answerable citing gold %d/%d (missed %v); wrong support %d; insufficient %d, gold among related %d; unanswerable graded supported %d/%d %v\n",
		n.Cited, n.Answerable, n.Missed, n.WrongSupport, n.Insufficient, n.GoldRelated, n.Supported, n.Unanswerable, n.FalseSupport)
	n.Report = report.String()
	t.Log("\n" + n.Report)
	return n
}

// goldInRelated reports whether a gold belief is among the first five
// candidates that share a term with the question, the related list an
// insufficient answer shows (cmd/mnemos maxRelated).
func goldInRelated(ans domain.Answer, gold []string) bool {
	shown := 0
	for _, c := range ans.Claims {
		if ans.ClaimTermCoverage[c.ID] <= 0 {
			continue
		}
		if slices.Contains(gold, c.ID) {
			return true
		}
		if shown++; shown == 5 {
			return false
		}
	}
	return false
}

func TestAnswerability_DevSuite(t *testing.T) {
	n := runAnswerabilitySuite(t, "recall_ranking.yaml")
	if path := os.Getenv("MNEMOS_ANSWERABILITY_DEV_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(n.Report), 0o600); err != nil {
			t.Fatalf("write report: %v", err)
		}
	}
	if n.Supported > devUnanswerableSupportedC {
		t.Errorf("unanswerable cases graded supported: %v", n.FalseSupport)
	}
	if n.Cited < devAnswerableCitedFloor {
		t.Errorf("answerable cases citing gold = %d, want at least %d (missed %v)", n.Cited, devAnswerableCitedFloor, n.Missed)
	}
}

// TestAnswerability_HeldOut scores the held-out family (#621). A verdict run:
// skipped unless MNEMOS_EVAL_HELDOUT=1, run once per arm, never while
// designing a change. It asserts nothing; the verdict compares arms as
// docs/notes/recall-621-605-preregistration.md says.
func TestAnswerability_HeldOut(t *testing.T) {
	if os.Getenv("MNEMOS_EVAL_HELDOUT") != "1" {
		t.Skip("held out: set MNEMOS_EVAL_HELDOUT=1 only for a verdict run (docs/notes/recall-621-605-preregistration.md)")
	}
	n := runAnswerabilitySuite(t, "heldout/recall_answerability.yaml")
	if path := os.Getenv("MNEMOS_ANSWERABILITY_HELDOUT_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(n.Report), 0o600); err != nil {
			t.Fatalf("write report: %v", err)
		}
	}
}

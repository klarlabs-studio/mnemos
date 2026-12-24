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
// change that lowers either fails here. This is the dev set: the extra and aa
// fixtures are held out and never read by a test.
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

func TestAnswerability_DevSuite(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "data", "eval", "recall_ranking.yaml"))
	if err != nil {
		t.Fatalf("read dev suite: %v", err)
	}
	var suite devSuite
	if err := yaml.Unmarshal(data, &suite); err != nil {
		t.Fatalf("parse dev suite: %v", err)
	}
	ctx := context.Background()
	conn, err := store.Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "dev.db"))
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
	answerable, cited, unanswerable, supported := 0, 0, 0, 0
	var missed, falseSupport []string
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
			answerable++
			if ok && citesGold {
				cited++
			} else {
				missed = append(missed, cs.ID)
			}
		} else {
			unanswerable++
			if ok {
				supported++
				falseSupport = append(falseSupport, cs.ID)
			}
		}
		fmt.Fprintf(&report, "%s %-13s %-21s cites %v\n", cs.ID, cs.Family, ans.Answerability, ans.SupportingClaimIDs)
	}
	fmt.Fprintf(&report, "answerable citing gold %d/%d (missed %v); unanswerable graded supported %d/%d %v\n",
		cited, answerable, missed, supported, unanswerable, falseSupport)
	t.Log("\n" + report.String())
	if path := os.Getenv("MNEMOS_ANSWERABILITY_DEV_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(report.String()), 0o600); err != nil {
			t.Fatalf("write report: %v", err)
		}
	}
	if supported > devUnanswerableSupportedC {
		t.Errorf("unanswerable cases graded supported: %v", falseSupport)
	}
	if cited < devAnswerableCitedFloor {
		t.Errorf("answerable cases citing gold = %d, want at least %d (missed %v)", cited, devAnswerableCitedFloor, missed)
	}
}

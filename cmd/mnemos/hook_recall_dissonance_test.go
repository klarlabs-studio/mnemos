package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/client"
	"go.klarlabs.de/mnemos/internal/domain"
)

// The recall hook injects the ranked retrieval candidates as ambient context
// and warns when they carry a recorded contradiction. #612 empties the answer's
// dissonances when no belief supports the question, so a hook that counted
// those lost the warning while still showing both contradicting beliefs.
// Candidate-set dissonances travel with the candidates, in diagnostics.
func TestRecallHook_WarnsOnCandidateDissonanceWhenUnsupported(t *testing.T) {
	conn, _ := seedAnswerabilityBrain(t)
	ctx := context.Background()
	now := time.Now().UTC()
	const rival = "cl-orchid-logs-rival"
	rivalText := "Orchid does not write structured audit logs"
	if err := conn.Events.Append(ctx, domain.Event{
		ID: "ev-" + rival, RunID: "answerability", SchemaVersion: "v1", SourceInputID: "answerability",
		Content: rivalText, Timestamp: now, IngestedAt: now,
	}); err != nil {
		t.Fatalf("event: %v", err)
	}
	if err := conn.Claims.Upsert(ctx, []domain.Claim{{
		ID: rival, Text: rivalText, Type: domain.ClaimTypeFact, Status: domain.ClaimStatusActive,
		Confidence: 0.8, TrustScore: 0.8, CreatedAt: now, ValidFrom: now.Add(-time.Hour),
	}}); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: rival, EventID: "ev-" + rival}}); err != nil {
		t.Fatalf("evidence: %v", err)
	}
	if err := conn.Relationships.Upsert(ctx, []domain.Relationship{{
		ID: "rel-orchid-logs", Type: domain.RelationshipTypeContradicts,
		FromClaimID: "cl-orchid-logs", ToClaimID: rival, CreatedAt: now,
	}}); err != nil {
		t.Fatalf("relationship: %v", err)
	}

	// The question names Orchid's audit logs but asks where they ship: no
	// belief supports it, and both contradicting beliefs are candidates.
	const question = "Where does Orchid ship its audit logs?"
	assertWarned := func(t *testing.T, texts []string, contra int) {
		t.Helper()
		joined := strings.Join(texts, "\n")
		if !strings.Contains(joined, "Orchid writes structured audit logs") || !strings.Contains(joined, rivalText) {
			t.Fatalf("both contradicting beliefs must be candidates; got %q", texts)
		}
		if contra == 0 {
			t.Fatalf("the candidates carry a recorded contradiction, but the hook counted none")
		}
	}

	t.Run("local", func(t *testing.T) {
		claims, contra := recallLocal(ctx, question, "global")
		texts := make([]string, 0, len(claims))
		for _, c := range claims {
			texts = append(texts, c.Text)
		}
		assertWarned(t, texts, contra)
		if !strings.Contains(renderRecall(claims, contra), "contradiction(s) recorded") {
			t.Fatalf("rendered context lost the contradiction warning:\n%s", renderRecall(claims, contra))
		}
	})

	t.Run("hosted", func(t *testing.T) {
		srv := httptest.NewServer(newServerMux(conn))
		defer srv.Close()
		cli := client.New(srv.URL, client.WithToken(readToken(t)))
		claims, contra := hostedRecall(ctx, cli, question, "", "global")
		texts := make([]string, 0, len(claims))
		for _, c := range claims {
			texts = append(texts, c.Text)
		}
		assertWarned(t, texts, contra)
	})

	// The evidence projection itself is unchanged: an unsupported answer
	// carries no dissonances outside diagnostics.
	t.Run("evidence stays empty", func(t *testing.T) {
		out, err := mcpRunQueryScoped(ctx, mcpQueryInput{Question: question, IncludeCandidates: true})
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		if out.supported() || len(out.Contradictions) != 0 || len(out.Claims) != 0 {
			t.Fatalf("unsupported answer must carry no evidence; got %s with %d beliefs, %d dissonances",
				out.Answerability, len(out.Claims), len(out.Contradictions))
		}
		if out.Diagnostics == nil || len(out.Diagnostics.Dissonances) == 0 {
			t.Fatalf("diagnostics must carry the candidates' dissonances")
		}
	})
}

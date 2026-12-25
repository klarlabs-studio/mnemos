package main

import (
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/query"
)

// The summary used to send people to `mnemos query "What contradicts?"`,
// which no stored sentence can answer (#634).
func TestExtractionSummaryShowsWhatContradicts(t *testing.T) {
	claims := []domain.Claim{
		{ID: "cl_1", Text: "The deployment succeeded", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusContested},
		{ID: "cl_2", Text: "The deployment failed", Type: domain.ClaimTypeFact, Status: domain.ClaimStatusContested},
	}
	rels := []domain.Relationship{
		{Type: domain.RelationshipTypeContradicts, FromClaimID: "cl_1", ToClaimID: "cl_2"},
		{Type: domain.RelationshipTypeContradicts, FromClaimID: "cl_1", ToClaimID: "cl_stored_before"},
		{Type: domain.RelationshipTypeSupports, FromClaimID: "cl_supporting", ToClaimID: "cl_2"},
	}
	out := captureStdout(t, func() { printExtractionSummary(claims, rels) })
	for _, want := range []string{"The deployment succeeded", "The deployment failed", "cl_1", "cl_2", "cl_stored_before", "mnemos resolve"} {
		if !strings.Contains(out, want) {
			t.Errorf("the summary does not show %q:\n%s", want, out)
		}
	}
	for _, not := range []string{"What contradicts?", "cl_supporting"} {
		if strings.Contains(out, not) {
			t.Errorf("the summary shows %q:\n%s", not, out)
		}
	}
	if out := captureStdout(t, func() { printExtractionSummary(claims[:1], nil) }); strings.Contains(out, "mnemos resolve") {
		t.Errorf("a summary without contradictions offers to resolve one:\n%s", out)
	}
}

func TestQualityForAPersonIsNotJSON(t *testing.T) {
	out := captureStdout(t, func() {
		printQuality(query.MemoryQualityMetrics{TotalClaims: 3, ContestedCount: 2, ContradictionCount: 1, AvgTrustScore: 0.8166})
	})
	if strings.Contains(out, "{") || strings.Contains(out, "avg_trust_score") {
		t.Errorf("still machine output:\n%s", out)
	}
	for _, want := range []string{"3", "2", "1", "0.82"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing:\n%s", want, out)
		}
	}
}

// Switched off on purpose is not a fault.
func TestHealthSkipsWhatIsTurnedOff(t *testing.T) {
	t.Setenv("MNEMOS_LLM_PROVIDER", "none")
	t.Setenv("MNEMOS_EMBED_PROVIDER", "")
	for _, c := range []healthCheck{probeLLM(t.Context()), probeEmbedding(t.Context())} {
		if c.Status != "skipped" {
			t.Errorf("%s is %q (%s), want skipped", c.Name, c.Status, c.Detail)
		}
	}
}

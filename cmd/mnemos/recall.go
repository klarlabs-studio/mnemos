package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/query"
)

// Recall on every surface is one pipeline:
//
//	surface input → recallParams → query.RecallRequest → query.Engine.Recall → recallOutput
//
// The CLI `query` command, the query_knowledge and recall_at_time MCP tools
// and REST /v1/search each translate their own spelling into recallParams and
// nothing else. Before this, each built AnswerOptions by hand: the CLI accepted
// YYYY-MM-DD where MCP demanded RFC3339, the CLI rejected hops above five while
// MCP clamped them, query_knowledge took no time bounds or trust floor at all,
// and the CLI ranked by keywords alone unless --embed was passed while MCP used
// the embeddings it found configured. The same question could get a different
// answer depending on where it was asked. TestRecallParity_EverySurfaceAgrees
// pins the shared path.

// recallParams is the surface-neutral recall input. Surfaces parse times with
// parseInstant, the one parser, before filling it.
type recallParams struct {
	Question       string
	RunID          string
	AsOf           time.Time // valid time
	RecordedAsOf   time.Time // transaction time (ADR 0036)
	Hops           int
	HopKinds       []domain.RelationshipType
	MinTrust       float64
	IncludeHistory bool
	Scope          domain.Scope
	Visibility     string
	Lifecycle      string
	// AllowedClaimIDs restricts the answer to these claims (CLI --entity).
	AllowedClaimIDs map[string]struct{}
	// Consumer is the one per-surface default: an agent caller gets
	// contradictions resolved for it, a person gets them explained.
	Consumer domain.Consumer
	// SkipAnswerText is set by surfaces that return beliefs only.
	SkipAnswerText bool
	// Behaviours a caller forces on; the shared cognitive defaults supply the
	// rest inside query.Engine.Recall.
	Prime, Salient, Hebbian, Reconsolidate, Inhibit bool
}

// request validates p and builds the engine request. Every error wraps
// query.ErrInvalidRecall, so a surface maps it to its user-error form once.
func (p recallParams) request() (query.RecallRequest, error) {
	visibility := domain.Visibility(strings.TrimSpace(p.Visibility))
	switch visibility {
	case "", domain.VisibilityPersonal, domain.VisibilityTeam, domain.VisibilityOrg:
	default:
		return query.RecallRequest{}, fmt.Errorf("%w: visibility must be personal, team or org, got %q", query.ErrInvalidRecall, p.Visibility)
	}
	return query.RecallRequest{
		Question: p.Question,
		RunID:    p.RunID,
		Options: query.AnswerOptions{
			Hops:            p.Hops,
			HopKinds:        p.HopKinds,
			MinTrust:        p.MinTrust,
			AsOf:            p.AsOf.UTC(),
			RecordedAsOf:    p.RecordedAsOf.UTC(),
			IncludeHistory:  p.IncludeHistory,
			Scope:           p.Scope,
			Visibility:      visibility,
			Lifecycle:       domain.ClaimLifecycle(strings.TrimSpace(p.Lifecycle)),
			AllowedClaimIDs: p.AllowedClaimIDs,
			Consumer:        p.Consumer,
			SkipAnswerText:  p.SkipAnswerText,
			Prime:           p.Prime,
			Salient:         p.Salient,
			Hebbian:         p.Hebbian,
			Reconsolidate:   p.Reconsolidate,
			Inhibit:         p.Inhibit,
		},
	}, nil
}

// parseInstant is the one timestamp parser for recall on every surface:
// empty is "not set"; otherwise YYYY-MM-DD (midnight UTC), RFC 3339 or RFC 3339
// with fractional seconds. The result is UTC.
func parseInstant(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized timestamp %q (want YYYY-MM-DD or RFC3339)", s)
}

// recallWith runs p on engine. It is the only place a surface calls the
// engine's recall.
func recallWith(ctx context.Context, engine query.Engine, p recallParams) (domain.Answer, error) {
	req, err := p.request()
	if err != nil {
		return domain.Answer{}, err
	}
	return engine.Recall(ctx, req)
}

// isInvalidRecall reports whether err is the caller's mistake.
func isInvalidRecall(err error) bool {
	return errors.Is(err, query.ErrInvalidRecall)
}

// recallOutput is the one serialised recall result, shared by MCP and the
// CLI's JSON output. Field names are the brain-native wire vocabulary.
//
// Answerability contract (#612, docs/recall-answerability.md):
// answerability is "supported" or "insufficient_evidence". When it is
// insufficient_evidence, beliefs, citations, dissonances and timeline are
// empty and confidence is 0 — nothing in them may be read as support — and
// the beliefs closest to the question appear under related, without being
// asked for, marked as not evidence; the full retrieval candidates appear
// under diagnostics only when the caller asked for them. A query or backend failure is an error on every surface,
// never an insufficient_evidence result.
type recallOutput struct {
	Answerability domain.Answerability `json:"answerability"`
	Answer        string               `json:"answer"`
	// Claims is the answer's evidence: every recalled belief when the answer
	// is supported (Citations names the ones that support it), none when it
	// is not.
	Claims []domain.Claim `json:"beliefs"`
	// Citations lists, in rank order, the IDs of the beliefs that support the
	// answer.
	Citations      []string              `json:"citations"`
	Contradictions []domain.Relationship `json:"dissonances"`
	Timeline       []string              `json:"timeline"`
	// Confidence is the ANSWER's confidence, computed over the supporting
	// beliefs alone; 0 when the evidence is insufficient. The candidate-set
	// score is diagnostics.candidate_confidence.
	Confidence float64 `json:"confidence"`
	// ClaimProvenance maps claim ID to "local" or a registry URL so the
	// agent can show which claims came from a federated registry.
	ClaimProvenance map[string]string `json:"belief_provenance,omitempty"`
	// ClaimHopDistance maps claim ID to the BFS hop count from the
	// directly-retrieved set (0 = direct, N>0 = expanded via N hops of
	// supports/contradicts). Empty when hops=0.
	ClaimHopDistance map[string]int `json:"belief_hop_distance,omitempty"`
	// Related is present on an insufficient_evidence answer, without being
	// asked for: the beliefs closest to the question, which are NOT evidence
	// for an answer. Absent from a supported answer.
	Related *recallRelated `json:"related,omitempty"`
	// Diagnostics is present only when the caller asked for candidates.
	Diagnostics *recallDiagnostics `json:"diagnostics,omitempty"`
}

// maxRelated bounds the related beliefs an insufficient answer lists; Total
// says how many there are in all.
const maxRelated = 5

// recallRelated shows what is stored near an unanswered question (#612). Its
// entries are not evidence: none of them states an answer, which is why the
// answer is insufficient_evidence.
type recallRelated struct {
	// Note says, in words, that the entries are not evidence.
	Note string `json:"note"`
	// Total counts the recalled beliefs that share at least one content term
	// with the question; Entries lists the first maxRelated of them.
	Total   int            `json:"total"`
	Entries []relatedEntry `json:"entries"`
	// keys holds the normalised text of every close belief, listed or not, so
	// merging two tiers can count a text both hold once. Not on the wire.
	keys []string
}

// relatedBelief is the slim shape of a related belief. It deliberately has no
// confidence field: nothing in related is a confidence in an answer.
type relatedBelief struct {
	ID         string  `json:"id"`
	Text       string  `json:"text"`
	Type       string  `json:"type"`
	Status     string  `json:"status"`
	TrustScore float64 `json:"trust_score"`
}

func toRelatedBelief(c domain.Claim) relatedBelief {
	return relatedBelief{ID: c.ID, Text: c.Text, Type: string(c.Type), Status: string(c.Status), TrustScore: c.TrustScore}
}

// relatedKey is the text identity two tiers' beliefs are compared on, as the
// federated merge compares beliefs.
func relatedKey(text string) string { return strings.ToLower(strings.TrimSpace(text)) }

// relatedEntry is one belief near the question, with the retrieval signals
// that put it there. Neither is a confidence in an answer.
type relatedEntry struct {
	Belief relatedBelief `json:"belief"`
	// RetrievalRank is the 1-based position recall ranked the belief at.
	RetrievalRank int `json:"retrieval_rank"`
	// TermCoverage is the share of the question's content terms the belief
	// contains.
	TermCoverage float64 `json:"term_coverage"`
	// Tier names the brain tier the entry came from ("repo" or "global")
	// when two tiers were merged; RetrievalRank is that tier's rank.
	Tier string `json:"tier,omitempty"`
}

// recallDiagnostics carries what retrieval found, kept apart from the
// answer's evidence. Candidates are NOT evidence: a candidate with
// supports=false shares some of the question's words and answers nothing.
type recallDiagnostics struct {
	Candidates []recallCandidate `json:"candidates"`
	// CandidateConfidence is the confidence blend over every candidate,
	// supporting or not — what `confidence` reported before #612.
	CandidateConfidence float64 `json:"candidate_confidence"`
	// Dissonances are the contradictions recorded among the candidates. They
	// are not part of an unsupported answer, but a reader that shows the
	// candidates (the recall hook) must still be able to warn about them.
	Dissonances []domain.Relationship `json:"dissonances"`
}

// recallCandidate is one ranked retrieval candidate.
type recallCandidate struct {
	Belief domain.Claim `json:"belief"`
	// Rank is the 1-based position recall ranked it at.
	Rank int `json:"rank"`
	// TermCoverage is the share of the question's content terms the belief
	// contains: the candidate score answerability is judged on.
	TermCoverage float64 `json:"term_coverage"`
	// Supports reports whether this candidate counts as support.
	Supports bool `json:"supports"`
}

// relatedNote says, on every surface, what the related beliefs are not.
const relatedNote = "The stored beliefs closest to the question. They are not evidence: none of them states an answer."

// insufficientAnswer is the prose of an unsupported answer. It replaces the
// engine's text, so the text cannot present a candidate ("the strongest
// signal is: …") as the answer, and it says both things a reader needs: there
// is not enough evidence, and what is listed under related is not proof.
func insufficientAnswer(r *recallRelated) string {
	if r == nil || r.Total == 0 {
		return "Not enough evidence to answer this question, and nothing stored is close to it."
	}
	return fmt.Sprintf("Not enough evidence to answer this question. The closest stored beliefs are listed under related "+
		"(%d of %d); they are not evidence for an answer.", len(r.Entries), r.Total)
}

// newRecallRelated lists the recalled beliefs that share at least one content
// term with the question, in rank order, the first maxRelated of them. A
// belief that shares none is not close and is not listed: an unknown subject
// says "nothing stored is close" instead of showing unrelated beliefs.
func newRecallRelated(a domain.Answer) *recallRelated {
	r := &recallRelated{Note: relatedNote, Entries: []relatedEntry{}}
	for i, c := range a.Claims {
		cov := a.ClaimTermCoverage[c.ID]
		if cov <= 0 {
			continue
		}
		r.Total++
		r.keys = append(r.keys, relatedKey(c.Text))
		if len(r.Entries) < maxRelated {
			r.Entries = append(r.Entries, relatedEntry{Belief: toRelatedBelief(c), RetrievalRank: i + 1, TermCoverage: cov})
		}
	}
	return r
}

// newRecallOutput projects a recalled answer onto the wire. includeCandidates
// adds the diagnostics block.
func newRecallOutput(a domain.Answer, includeCandidates bool) recallOutput {
	out := recallOutput{
		Answerability:  a.Answerability,
		Claims:         []domain.Claim{},
		Citations:      []string{},
		Contradictions: []domain.Relationship{},
		Timeline:       []string{},
	}
	if includeCandidates {
		out.Diagnostics = newRecallDiagnostics(a)
	}
	if a.Answerability != domain.AnswerabilitySupported {
		out.Answerability = domain.AnswerabilityInsufficientEvidence
		out.Related = newRecallRelated(a)
		out.Answer = insufficientAnswer(out.Related)
		return out
	}
	out.Answer = a.AnswerText
	out.Claims = append(out.Claims, a.Claims...)
	out.Citations = append(out.Citations, a.SupportingClaimIDs...)
	out.Contradictions = append(out.Contradictions, a.Contradictions...)
	out.Timeline = append(out.Timeline, a.TimelineEventIDs...)
	out.Confidence = a.SupportConfidence
	out.ClaimProvenance = a.ClaimProvenance
	out.ClaimHopDistance = a.ClaimHopDistance
	return out
}

func newRecallDiagnostics(a domain.Answer) *recallDiagnostics {
	supports := make(map[string]struct{}, len(a.SupportingClaimIDs))
	for _, id := range a.SupportingClaimIDs {
		supports[id] = struct{}{}
	}
	d := &recallDiagnostics{
		Candidates:          make([]recallCandidate, 0, len(a.Claims)),
		CandidateConfidence: a.Confidence,
		Dissonances:         append([]domain.Relationship{}, a.Contradictions...),
	}
	for i, c := range a.Claims {
		_, ok := supports[c.ID]
		d.Candidates = append(d.Candidates, recallCandidate{Belief: c, Rank: i + 1, TermCoverage: a.ClaimTermCoverage[c.ID], Supports: ok})
	}
	return d
}

// supported reports whether the output answers its question.
func (o recallOutput) supported() bool {
	return o.Answerability == domain.AnswerabilitySupported
}

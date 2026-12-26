package main

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	mnemos "go.klarlabs.de/mnemos"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
)

// Claim CRUD parity (v0.67): single-claim Get, lifecycle transitions, novelty
// classification, and the decision browse surface — the library reads/writes
// an out-of-process consumer previously couldn't reach. All delegate to the
// Memory facade; 503 when it's unavailable.

// notFound reports whether an error is a facade "not found" (vs a real fault),
// so a missing id maps to 404 rather than 500. The library has no sentinel, so
// this matches on the message the Get/GetDecision paths produce.
func notFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not found")
}

// --- GET /v1/beliefs/{id} -----------------------------------------------------

type fullClaimDTO struct {
	ID         string  `json:"id"`
	Statement  string  `json:"statement"`
	Type       string  `json:"type"`
	Confidence float64 `json:"confidence"`
	TrustScore float64 `json:"trust_score"`
	Lifecycle  string  `json:"lifecycle,omitempty"`
	ValidFrom  string  `json:"valid_from,omitempty"`
	ValidUntil string  `json:"valid_until,omitempty"`
	RecordedAt string  `json:"recorded_at,omitempty"`
}

func makeGetClaimHandler(mem mnemos.Memory, claimID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mem := scopedMem(r.Context(), mem)
		if !requireGET(w, r) || memUnavailable(w, mem) {
			return
		}
		c, err := mem.Get(r.Context(), claimID)
		if err != nil {
			if notFound(err) {
				writeError(w, http.StatusNotFound, "claim not found")
				return
			}
			writeInternalError(w, "get claim", err)
			return
		}
		dto := fullClaimDTO{
			ID: c.ID, Statement: c.Statement, Type: c.Type,
			Confidence: c.Confidence, TrustScore: c.TrustScore, Lifecycle: string(c.Lifecycle),
		}
		if !c.ValidFrom.IsZero() {
			dto.ValidFrom = c.ValidFrom.UTC().Format(time.RFC3339)
		}
		if c.ValidUntil != nil && !c.ValidUntil.IsZero() {
			dto.ValidUntil = c.ValidUntil.UTC().Format(time.RFC3339)
		}
		if !c.RecordedAt.IsZero() {
			dto.RecordedAt = c.RecordedAt.UTC().Format(time.RFC3339)
		}
		writeJSON(w, http.StatusOK, dto)
	}
}

// --- POST /v1/beliefs/{id}/lifecycle ------------------------------------------

func makeLifecycleHandler(mem mnemos.Memory, claimID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mem := scopedMem(r.Context(), mem)
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if memUnavailable(w, mem) || !requireScope(w, r, domain.ScopeClaimsWrite) {
			return
		}
		var req struct {
			Lifecycle string `json:"lifecycle"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "decode body: "+err.Error())
			return
		}
		lc := mnemos.ClaimLifecycle(req.Lifecycle)
		switch lc {
		case mnemos.ClaimLifecycleCandidate, mnemos.ClaimLifecyclePromoted, mnemos.ClaimLifecycleSuperseded:
		default:
			writeError(w, http.StatusBadRequest, "lifecycle must be candidate, promoted, or superseded")
			return
		}
		if err := mem.SetClaimLifecycle(r.Context(), claimID, lc); err != nil {
			if notFound(err) {
				writeError(w, http.StatusNotFound, "claim not found")
				return
			}
			writeInternalError(w, "set claim lifecycle", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"claim_id": claimID, "lifecycle": req.Lifecycle})
	}
}

// --- POST /v1/classify -------------------------------------------------------

type assimilationDTO struct {
	Kind       string  `json:"kind"`
	AnchorID   string  `json:"anchor_id,omitempty"`
	AnchorText string  `json:"anchor_text,omitempty"`
	Confidence float64 `json:"confidence"`
}

func makeClassifyHandler(mem mnemos.Memory) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mem := scopedMem(r.Context(), mem)
		// A read (novelty check, no side effects) → GET, so it needs no token.
		if !requireGET(w, r) || memUnavailable(w, mem) {
			return
		}
		text := r.URL.Query().Get("text")
		if strings.TrimSpace(text) == "" {
			writeError(w, http.StatusBadRequest, "text is required")
			return
		}
		a, err := mem.ClassifyClaim(r.Context(), text)
		if err != nil {
			writeInternalError(w, "classify", err)
			return
		}
		writeJSON(w, http.StatusOK, assimilationDTO{a.Kind, a.AnchorID, a.AnchorText, a.Confidence})
	}
}

// --- decisions ---------------------------------------------------------------

type decisionDTO struct {
	ID           string   `json:"id"`
	Statement    string   `json:"statement"`
	Plan         string   `json:"plan,omitempty"`
	Reasoning    string   `json:"reasoning,omitempty"`
	RiskLevel    string   `json:"risk_level,omitempty"`
	Beliefs      []string `json:"beliefs,omitempty"`
	Alternatives []string `json:"alternatives,omitempty"`
	OutcomeID    string   `json:"outcome_id,omitempty"`
	ChosenAt     string   `json:"chosen_at,omitempty"`
	// Expectation is the outcome the decision was expected to produce.
	Expectation *decisionOutcomeDTO `json:"expectation,omitempty"`
	decisionOriginDTO
}

func decisionToDTO(d mnemos.Decision) decisionDTO {
	dto := decisionDTO{
		ID: d.ID, Statement: d.Statement, Plan: d.Plan, Reasoning: d.Reasoning,
		RiskLevel: d.RiskLevel, Beliefs: d.Beliefs, Alternatives: d.Alternatives, OutcomeID: d.OutcomeID,
	}
	if !d.ChosenAt.IsZero() {
		dto.ChosenAt = d.ChosenAt.UTC().Format(time.RFC3339)
	}
	dto.Expectation = decisionOutcomeToDTO(d.Expectation)
	dto.decisionOriginDTO = decisionOriginToDTO(d)
	return dto
}

// makeDecisionsHandler serves /v1/decisions:
//
//	GET  ?limit=        → the decision browse list
//	GET  ?overdue=true  → only decisions whose outcome is overdue
//	GET  ?ref=          → only decisions linked to that work; suggested=true
//	                      also counts links nobody has confirmed
//	POST                → record a decision (requires claims:write)
func makeDecisionsHandler(mem mnemos.Memory, gw *govwrite.Writer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mem := scopedMem(r.Context(), mem)
		if r.Method == http.MethodPost {
			recordDecisionHandler(mem, w, r)
			return
		}
		if !requireGET(w, r) || memUnavailable(w, mem) {
			return
		}
		overdue := false
		if v := r.URL.Query().Get("overdue"); v != "" {
			var err error
			if overdue, err = strconv.ParseBool(v); err != nil {
				writeError(w, http.StatusBadRequest, "overdue must be true or false")
				return
			}
		}
		if ref := r.URL.Query().Get("ref"); ref != "" {
			listDecisionsByReference(w, r, mem, connOf(scopedWriter(r.Context(), gw)), ref, overdue)
			return
		}
		decisions, err := listDecisionsFor(r.Context(), mem, connOf(scopedWriter(r.Context(), gw)), overdue, parseLimitQuery(r, 50))
		if errors.Is(err, mnemos.ErrExpectationsUnsupported) {
			writeError(w, http.StatusNotImplemented, "expectations not supported by this store")
			return
		}
		if err != nil {
			writeInternalError(w, "list decisions", err)
			return
		}
		out := make([]decisionDTO, 0, len(decisions))
		for _, d := range decisions {
			out = append(out, decisionToDTO(d))
		}
		writeJSON(w, http.StatusOK, map[string]any{"decisions": out})
	}
}

// recordDecisionRequest is the POST /v1/decisions body. The id is assigned by
// the server, as record_decision does.
type recordDecisionRequest struct {
	Statement    string   `json:"statement"`
	Plan         string   `json:"plan,omitempty"`
	Reasoning    string   `json:"reasoning,omitempty"`
	RiskLevel    string   `json:"risk_level"`
	Beliefs      []string `json:"beliefs,omitempty"`
	Alternatives []string `json:"alternatives,omitempty"`
	OutcomeID    string   `json:"outcome_id,omitempty"`
	ChosenAt     string   `json:"chosen_at,omitempty"`
	DecidedBy    string   `json:"decided_by,omitempty"`
	Service      string   `json:"service,omitempty"`
	Env          string   `json:"env,omitempty"`
	Team         string   `json:"team,omitempty"`
	References   []string `json:"references,omitempty"`
	// Expectation is the decision's expected outcome (ADR 0049).
	Expectation *decisionExpectationInput `json:"expectation,omitempty"`
}

// recordDecisionHandler records a decision through mcpRunRecordDecision, the
// record_decision MCP tool's implementation (validation, then the governed
// writer opened for the request's tenant), and answers 201 with the decision
// as the store returns it.
func recordDecisionHandler(mem mnemos.Memory, w http.ResponseWriter, r *http.Request) {
	if !requireScope(w, r, domain.ScopeClaimsWrite) || memUnavailable(w, mem) {
		return
	}
	var req recordDecisionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Statement) == "" {
		writeError(w, http.StatusBadRequest, "statement is required")
		return
	}
	// The REST body and the MCP input carry the same fields under each
	// transport's own JSON spelling, so the compiler keeps them in step.
	out, err := mcpRunRecordDecision(r.Context(), actorFromContext(r.Context()), mcpRecordDecisionInput(req))
	if err != nil {
		if msg, ok := userInputMessage(err.Error()); ok {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		writeInternalError(w, "record decision", err)
		return
	}
	stored, err := mem.GetDecision(r.Context(), out.ID)
	if err != nil {
		writeInternalError(w, "read recorded decision", err)
		return
	}
	writeJSON(w, http.StatusCreated, decisionToDTO(stored))
}

// makeDecisionSubresourceHandler serves GET /v1/decisions/{id},
// GET /v1/decisions/{id}/history (ADR 0052),
// POST and DELETE /v1/decisions/{id}/references (ADR 0051) and
// POST /v1/decisions/{id}/observation (ADR 0049).
func makeDecisionSubresourceHandler(mem mnemos.Memory, gw *govwrite.Writer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/decisions/"), "/"); len(parts) == 2 {
			switch {
			case parts[0] != "" && parts[1] == "observation":
				makeDecisionObservationHandler(gw, parts[0])(w, r)
			case parts[0] != "" && parts[1] == "references":
				decisionReferencesHandler(scopedMem(r.Context(), mem), parts[0], w, r)
			case parts[0] != "" && parts[1] == "history":
				makeDecisionHistoryHandler(gw, parts[0])(w, r)
			default:
				writeError(w, http.StatusNotFound, "not found")
			}
			return
		}
		mem := scopedMem(r.Context(), mem)
		if !requireGET(w, r) || memUnavailable(w, mem) {
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/v1/decisions/")
		if id == "" || strings.Contains(id, "/") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		d, err := mem.GetDecision(r.Context(), id)
		if err != nil {
			if notFound(err) {
				writeError(w, http.StatusNotFound, "decision not found")
				return
			}
			writeInternalError(w, "get decision", err)
			return
		}
		visible, err := hideOutcomesOutsideRuns(r.Context(), connOf(scopedWriter(r.Context(), gw)), []mnemos.Decision{d})
		if err != nil {
			writeInternalError(w, "get decision", err)
			return
		}
		d = visible[0]
		writeJSON(w, http.StatusOK, decisionToDTO(d))
	}
}

package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"go.klarlabs.de/mcp/protocol"
	"go.klarlabs.de/mnemos"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	"go.klarlabs.de/mnemos/internal/store"
)

// The task, pull request, commit or ADR a decision belongs to (ADR 0051), on
// the command line, REST and MCP.

type decisionReferenceDTO struct {
	Kind   string            `json:"kind" jsonschema:"description=task | pull_request | commit | adr"`
	Ref    string            `json:"ref"`
	Origin string            `json:"origin" jsonschema:"description=given | suggested (found in the text, confirmed by nobody)"`
	By     decisionWriterDTO `json:"by"`
	At     string            `json:"at,omitempty"`
}

type decisionReferenceChangeDTO struct {
	Change string            `json:"change" jsonschema:"description=given | suggested | accepted | removed"`
	Kind   string            `json:"kind"`
	Ref    string            `json:"ref"`
	By     decisionWriterDTO `json:"by"`
	At     string            `json:"at,omitempty"`
}

type mcpLinkDecisionInput struct {
	ID         string   `json:"id" jsonschema:"required,description=The decision id"`
	References []string `json:"references" jsonschema:"required,description=What the decision belongs to, each as kind=ref: task=owner/repo#1, pull_request=owner/repo#2, commit=owner/repo@<full SHA>, adr=owner/repo:path"`
}

type mcpUnlinkDecisionInput struct {
	ID        string `json:"id" jsonschema:"required,description=The decision id"`
	Reference string `json:"reference" jsonschema:"required,description=The reference to take away, as kind=ref"`
}

// changeReferences runs change on a writer for the request's tenant.
func changeReferences(ctx context.Context, change func(*govwrite.Writer) error) error {
	w, err := openWriter(ctx)
	if err != nil {
		return err
	}
	defer closeWriter(w)
	return change(w)
}

// mcpChangeReferences runs change and returns the decision as it is afterwards.
func mcpChangeReferences(ctx context.Context, mem mnemos.Memory, id string, change func(*govwrite.Writer) error) (mcpDecisionOutput, error) {
	err := changeReferences(ctx, change)
	switch {
	case errors.Is(err, domain.ErrDecisionNotFound):
		return mcpDecisionOutput{}, protocol.NewNotFound("no decision with id " + id)
	case domain.IsReferenceInputError(err):
		return mcpDecisionOutput{}, userInputError(err)
	case err != nil:
		return mcpDecisionOutput{}, err
	}
	return mcpGetDecision(ctx, mem, mcpGetDecisionInput{ID: id})
}

// decisionReferencesHandler serves /v1/decisions/{id}/references:
//
//	POST          {"references": ["task=owner/repo#1"]} → link
//	DELETE ?ref=  → take one away
//
// Both need claims:write and answer with the decision.
func decisionReferencesHandler(mem mnemos.Memory, id string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !requireScope(w, r, domain.ScopeClaimsWrite) || memUnavailable(w, mem) {
		return
	}
	var change func(*govwrite.Writer) error
	if r.Method == http.MethodDelete {
		change = func(gw *govwrite.Writer) error {
			return govwrite.UnlinkByForm(r.Context(), gw, id, r.URL.Query().Get("ref"))
		}
	} else {
		var body struct {
			References []string `json:"references"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}
		if len(body.References) == 0 {
			writeError(w, http.StatusBadRequest, "references is required")
			return
		}
		change = func(gw *govwrite.Writer) error {
			return govwrite.LinkByForm(r.Context(), gw, id, body.References)
		}
	}
	var stored mnemos.Decision
	err := changeReferences(r.Context(), change)
	if err == nil {
		stored, err = mem.GetDecision(r.Context(), id)
	}
	switch {
	case errors.Is(err, domain.ErrDecisionNotFound):
		writeError(w, http.StatusNotFound, "decision not found")
	case errors.Is(err, domain.ErrReferenceNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case domain.IsReferenceInputError(err):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		writeInternalError(w, "change decision references", err)
	default:
		writeJSON(w, http.StatusOK, decisionToDTO(stored))
	}
}

func handleDecisionLink(ctx context.Context, args []string, unlink bool) {
	if !unlink && len(args) > 0 && args[0] == "--suggest" {
		handleDecisionSuggest(ctx, args[1:])
		return
	}
	if unlink && len(args) != 2 {
		exitWithMnemosError(false, NewUserError("usage: decision unlink <decision-id> <kind>=<reference>; the link stays in decision history, only decision delete removes it for good"))
		return
	}
	if len(args) < 2 {
		exitWithMnemosError(false, NewUserError("usage: decision link <decision-id> <kind>=<reference> ..."))
		return
	}
	w, err := openWriter(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeWriter(w)
	if unlink {
		err = govwrite.UnlinkByForm(ctx, w, args[0], args[1])
	} else {
		err = govwrite.LinkByForm(ctx, w, args[0], args[1:])
	}
	switch {
	case errors.Is(err, domain.ErrDecisionNotFound):
		exitWithMnemosError(false, NewUserError("there is no decision %s", args[0]))
	case domain.IsReferenceInputError(err):
		exitWithMnemosError(false, NewUserError("%v", err))
	case err != nil:
		exitWithMnemosError(false, NewSystemError(err, "change references"))
	default:
		showDecision(ctx, w.Conn(), args[0])
	}
}

// listDecisionsByReference answers GET /v1/decisions?ref=.
func listDecisionsByReference(w http.ResponseWriter, r *http.Request, mem mnemos.Memory, conn *store.Conn, ref string, overdue bool) {
	if overdue {
		writeError(w, http.StatusBadRequest, "ask for ref or for overdue, not for both")
		return
	}
	suggested := false
	if v := r.URL.Query().Get("suggested"); v != "" {
		var err error
		if suggested, err = strconv.ParseBool(v); err != nil {
			writeError(w, http.StatusBadRequest, "suggested must be true or false")
			return
		}
	}
	decisions, err := mem.ListDecisionsByReference(r.Context(), ref, suggested, parseLimitQuery(r, 50))
	if domain.IsReferenceInputError(err) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err == nil {
		decisions, err = hideOutcomesOutsideRuns(r.Context(), conn, decisions)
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

package main

import (
	"context"
	"errors"
	"net/http"

	"go.klarlabs.de/mcp/protocol"
	"go.klarlabs.de/mnemos"
	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	"go.klarlabs.de/mnemos/internal/store"
)

// Who decided, who recorded and when, and what a decision said before (ADR
// 0052), in one wire form for REST, MCP and `decision history`.

// decisionWriterDTO is who made a change, as far as mnemos could see.
type decisionWriterDTO struct {
	Kind    string `json:"kind" jsonschema:"description=person | agent | configured_user (a user id from the settings; it does not show who was typing) | unknown"`
	ID      string `json:"id,omitempty"`
	Session string `json:"session,omitempty"`
	ForUser string `json:"for_user,omitempty" jsonschema:"description=The user whose token or setting an agent used"`
}

func writtenByToDTO(by domain.WrittenBy) decisionWriterDTO {
	by = by.OrUnknown()
	return decisionWriterDTO{Kind: string(by.Kind), ID: by.ID, Session: by.Session, ForUser: by.ForUser}
}

func decisionWriterToDTO(by *mnemos.DecisionWriter) *decisionWriterDTO {
	if by == nil {
		return nil
	}
	return &decisionWriterDTO{Kind: by.Kind, ID: by.ID, Session: by.Session, ForUser: by.ForUser}
}

// decisionOriginDTO is part of every decision that is read: who made, recorded
// and settled it, and where it applies.
type decisionOriginDTO struct {
	DecidedBy  string             `json:"decided_by,omitempty" jsonschema:"description=Who made the decision, as its recorder states it: person:<name> | agent:<name> | unknown"`
	StatedBy   *decisionWriterDTO `json:"decided_by_stated_by,omitempty" jsonschema:"description=Who stated decided_by"`
	RecordedBy *decisionWriterDTO `json:"recorded_by,omitempty"`
	RecordedAt string             `json:"recorded_at,omitempty"`
	OutcomeBy  *decisionWriterDTO `json:"outcome_by,omitempty" jsonschema:"description=Who attached the outcome"`
	OutcomeAt  string             `json:"outcome_at,omitempty"`
	Versions   int                `json:"versions,omitempty" jsonschema:"description=How many states the decision has had, this one included; decision_history returns them"`
	Service    string             `json:"service,omitempty"`
	Env        string             `json:"env,omitempty"`
	Team       string             `json:"team,omitempty"`
	// References are the work the decision belongs to (ADR 0051).
	References []decisionReferenceDTO `json:"references,omitempty"`
}

func decisionOriginToDTO(d mnemos.Decision) decisionOriginDTO {
	out := decisionOriginDTO{
		DecidedBy: d.DecidedBy, StatedBy: decisionWriterToDTO(d.Origin.StatedBy),
		RecordedAt: rfc3339OrEmpty(d.Origin.RecordedAt), OutcomeBy: decisionWriterToDTO(d.Origin.OutcomeBy),
		OutcomeAt: rfc3339OrEmpty(d.Origin.OutcomeAt), Versions: d.Origin.Versions,
		Service: d.Service, Env: d.Env, Team: d.Team,
	}
	for _, r := range d.References {
		out.References = append(out.References, decisionReferenceDTO{
			Kind: r.Kind, Ref: r.Ref, Origin: r.Origin, By: *decisionWriterToDTO(&r.By), At: rfc3339OrEmpty(r.At),
		})
	}
	if d.Origin.Versions > 0 {
		out.RecordedBy = decisionWriterToDTO(&d.Origin.RecordedBy)
	}
	return out
}

// decisionVersionDTO is a decision as it was after one change.
type decisionVersionDTO struct {
	Version int               `json:"version"`
	Change  string            `json:"change" jsonschema:"description=recorded | revised | outcome_attached | imported (a state left by a mnemos that keeps no versions)"`
	By      decisionWriterDTO `json:"by"`
	At      string            `json:"at,omitempty" jsonschema:"description=Absent when nobody knows"`
	// State is the decision after the change.
	State *decisionStateDTO `json:"state,omitempty" jsonschema:"description=Absent when a later mnemos wrote it in a form this one cannot read"`
}

type decisionStateDTO struct {
	Statement    string   `json:"statement"`
	Plan         string   `json:"plan,omitempty"`
	Reasoning    string   `json:"reasoning,omitempty"`
	RiskLevel    string   `json:"risk_level"`
	Beliefs      []string `json:"beliefs,omitempty"`
	Alternatives []string `json:"alternatives,omitempty"`
	OutcomeID    string   `json:"outcome_id,omitempty"`
	Service      string   `json:"service,omitempty"`
	Env          string   `json:"env,omitempty"`
	Team         string   `json:"team,omitempty"`
	DecidedBy    string   `json:"decided_by"`
}

// decisionHistoryDTO is every state a decision has had, oldest first.
type decisionHistoryDTO struct {
	DecisionID string               `json:"decision_id"`
	Versions   []decisionVersionDTO `json:"versions"`
	// References is every change to the decision's references, oldest first.
	References []decisionReferenceChangeDTO `json:"references,omitempty"`
}

func decisionHistoryOf(ctx context.Context, conn *store.Conn, id string) (decisionHistoryDTO, error) {
	versions, err := conn.Decisions.ListVersions(ctx, id)
	if err != nil {
		return decisionHistoryDTO{}, err
	}
	out := decisionHistoryDTO{DecisionID: id, Versions: make([]decisionVersionDTO, 0, len(versions))}
	for _, v := range versions {
		dto := decisionVersionDTO{Version: v.Version, Change: string(v.Change), At: rfc3339OrEmpty(v.At), By: writtenByToDTO(v.By)}
		if s := v.State; !v.Unreadable {
			dto.State = &decisionStateDTO{
				Statement: s.Statement, Plan: s.Plan, Reasoning: s.Reasoning, RiskLevel: string(s.RiskLevel), Beliefs: s.Beliefs,
				Alternatives: s.Alternatives, OutcomeID: s.OutcomeID, DecidedBy: s.DecidedBy.String(),
				Service: s.Scope.Service, Env: s.Scope.Env, Team: s.Scope.Team,
			}
		}
		out.Versions = append(out.Versions, dto)
	}
	changes, err := decisionread.ReferenceHistory(ctx, conn, id)
	if err != nil {
		return decisionHistoryDTO{}, err
	}
	for _, c := range changes {
		out.References = append(out.References, decisionReferenceChangeDTO{
			Change: c.Change, Kind: c.Kind, Ref: c.Ref, By: decisionWriterDTO(c.By), At: rfc3339OrEmpty(c.At),
		})
	}
	return out, nil
}

// makeDecisionHistoryHandler serves GET /v1/decisions/{id}/history.
func makeDecisionHistoryHandler(gw *govwrite.Writer, id string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireGET(w, r) {
			return
		}
		conn := connOf(scopedWriter(r.Context(), gw))
		if conn == nil {
			writeError(w, http.StatusServiceUnavailable, "store unavailable")
			return
		}
		out, err := decisionHistoryOf(r.Context(), conn, id)
		if errors.Is(err, domain.ErrDecisionNotFound) {
			writeError(w, http.StatusNotFound, "decision not found")
			return
		}
		if err != nil {
			writeInternalError(w, "decision history", err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

type mcpDecisionHistoryInput struct {
	ID string `json:"id" jsonschema:"required,description=The decision id"`
}

func mcpDecisionHistory(ctx context.Context, in mcpDecisionHistoryInput) (decisionHistoryDTO, error) {
	conn, err := openConn(ctx)
	if err != nil {
		return decisionHistoryDTO{}, err
	}
	defer closeConn(conn)
	out, err := decisionHistoryOf(ctx, conn, in.ID)
	if errors.Is(err, domain.ErrDecisionNotFound) {
		return decisionHistoryDTO{}, protocol.NewNotFound("no decision with id " + in.ID)
	}
	return out, err
}

func handleDecisionHistory(args []string) {
	ctx := context.Background()
	if len(args) != 1 {
		exitWithMnemosError(false, NewUserError("usage: decision history <decision-id> | --deletions"))
		return
	}
	if args[0] == "--deletions" {
		showDecisionDeletions(ctx)
		return
	}
	conn, err := openConn(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeConn(conn)
	out, err := decisionHistoryOf(ctx, conn, args[0])
	if errors.Is(err, domain.ErrDecisionNotFound) {
		exitWithMnemosError(false, NewUserError("there is no decision %s", args[0]))
		return
	}
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "decision history"))
		return
	}
	emitJSON(out)
}

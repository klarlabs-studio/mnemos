package main

import (
	"context"
	"errors"
	"fmt"

	"go.klarlabs.de/mnemos/internal/domain"
)

// decisionDeleteLimits is what `decision delete` cannot do. It is shown before
// the question, so that nobody relies on it for a password.
const decisionDeleteLimits = `This removes the decision, all its versions, its expected outcome and search
vector, and its id from associations and incidents. It cannot be undone.

It does not reach backups, exports, copies of the database, logs, or anything
already sent to a model or another program. The database can keep deleted text
in its files until it reuses the space. Change a password that was recorded;
deleting it is not enough.
`

type decisionDeleteDTO struct {
	Deleted bool `json:"deleted"`
	// Kept names what the decision was linked to, which stays.
	Kept decisionKeptDTO `json:"kept"`
	Note string          `json:"note"`
}

type decisionKeptDTO struct {
	Beliefs   []string `json:"beliefs"`
	OutcomeID string   `json:"outcome_id,omitempty"`
}

// handleDecisionDelete deletes one decision (ADR 0052, section 8). There is no
// such tool on MCP: an agent must not remove its own traces with a tool made for
// people.
func handleDecisionDelete(ctx context.Context, args []string, f Flags) {
	if len(args) != 1 {
		exitWithMnemosError(false, NewUserError("usage: decision delete <decision-id> [--yes]"))
		return
	}
	w, err := openWriter(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeWriter(w)
	d, err := w.Conn().Decisions.GetByID(ctx, args[0])
	if errors.Is(err, domain.ErrDecisionNotFound) {
		exitWithMnemosError(false, NewUserError("there is no decision %s", args[0]))
		return
	}
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "get decision"))
		return
	}
	if !f.Yes && stdinIsInteractive() {
		fmt.Printf("%s\n%s\n", d.Statement, decisionDeleteLimits)
	}
	confirmDestructiveOrExit(f, fmt.Sprintf("Delete decision %s from %s?", d.ID, displayDSN()))
	if err := w.DeleteDecision(ctx, d.ID); err != nil {
		exitWithMnemosError(false, NewSystemError(err, "delete decision"))
		return
	}
	beliefs := d.Beliefs
	if beliefs == nil {
		beliefs = []string{}
	}
	emitJSON(decisionDeleteDTO{
		Deleted: true, Kept: decisionKeptDTO{Beliefs: beliefs, OutcomeID: d.OutcomeID},
		Note: "Beliefs, actions, outcomes and the episodes a text came from stay. The history of a belief can still name the decision's id, never its text. " +
			"What beliefs gained or lost through this decision goes with the next consolidation. " +
			"Backups, exports, copies and logs are not reached; change a password that was recorded.",
	})
}

type decisionDeletionDTO struct {
	By decisionWriterDTO `json:"by"`
	At string            `json:"at"`
}

// showDecisionDeletions lists that decisions were deleted, by whom and when. No
// line says which.
func showDecisionDeletions(ctx context.Context) {
	conn, err := openConn(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeConn(conn)
	deletions, err := conn.Decisions.ListDeletions(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "list deletions"))
		return
	}
	out := make([]decisionDeletionDTO, 0, len(deletions))
	for _, d := range deletions {
		out = append(out, decisionDeletionDTO{By: writtenByToDTO(d.By), At: rfc3339OrEmpty(d.At)})
	}
	emitJSON(map[string]any{"deletions": out})
}

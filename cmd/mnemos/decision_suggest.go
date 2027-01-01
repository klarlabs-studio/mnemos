package main

import (
	"context"
	"errors"
	"slices"
	"strings"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
)

// referenceSuggestions is what `decision link --suggest` found and wrote.
type referenceSuggestions struct {
	Suggested []suggestedReference `json:"suggested"`
	// NoRepository are numbers such as #12 that name no repository.
	NoRepository []bareNumbers `json:"no_repository"`
	// NoRoom are references a decision has no place left for.
	NoRoom []suggestedReference `json:"no_room,omitempty"`
}

type suggestedReference struct {
	DecisionID string `json:"decision_id"`
	Reference  string `json:"reference"`
	// Accept is the command that confirms it.
	Accept string `json:"accept,omitempty"`
}

type bareNumbers struct {
	DecisionID string   `json:"decision_id"`
	Numbers    []string `json:"numbers"`
}

// suggestReferences links what the text of a decision, or of every decision
// when id is empty, names in an exact form, marked as suggested. What the
// decision has or ever had is left alone. Nothing is opened and no model is
// asked.
func suggestReferences(ctx context.Context, w *govwrite.Writer, id string) (referenceSuggestions, error) {
	out := referenceSuggestions{Suggested: []suggestedReference{}, NoRepository: []bareNumbers{}}
	conn := w.Conn()
	var decisions []domain.Decision
	if id == "" {
		all, err := conn.Decisions.ListAll(ctx)
		if err != nil {
			return out, err
		}
		decisions = all
	} else {
		d, err := conn.Decisions.GetByID(ctx, id)
		if err != nil {
			return out, err
		}
		decisions = []domain.Decision{d}
	}
	slices.SortFunc(decisions, func(a, b domain.Decision) int { return strings.Compare(a.ID, b.ID) })

	for _, d := range decisions {
		text := strings.Join(append([]string{d.Statement, d.Plan, d.Reasoning}, d.Alternatives...), "\n")
		found, bare := domain.ReferencesInText(text)
		if len(bare) > 0 {
			out.NoRepository = append(out.NoRepository, bareNumbers{DecisionID: d.ID, Numbers: bare})
		}
		if len(found) == 0 {
			continue
		}
		history, err := conn.DecisionRefs.History(ctx, d.ID)
		if err != nil {
			return out, err
		}
		stored, err := conn.DecisionRefs.List(ctx, []string{d.ID})
		if err != nil {
			return out, err
		}
		had := map[domain.Reference]bool{}
		for _, c := range history {
			had[c.Reference] = true
		}
		for _, r := range stored[d.ID] {
			had[r.Reference] = true
		}
		room := domain.MaxDecisionReferences - len(stored[d.ID])
		var add []domain.Reference
		for _, r := range found {
			if had[r] || had[twin(r)] {
				continue
			}
			// Seen once, whether or not there is room: its other reading is
			// the same number.
			had[r] = true
			if len(add) == room {
				out.NoRoom = append(out.NoRoom, suggestedReference{DecisionID: d.ID, Reference: r.String()})
				continue
			}
			add = append(add, r)
		}
		if err := w.SuggestReferences(ctx, d.ID, add); err != nil {
			return out, err
		}
		for _, r := range add {
			out.Suggested = append(out.Suggested, suggestedReference{
				DecisionID: d.ID, Reference: r.String(), Accept: "mnemos decision link " + d.ID + " " + r.String(),
			})
		}
	}
	return out, nil
}

// twin is the other reading of a number: GitHub numbers tasks and pull requests
// in one sequence.
func twin(r domain.Reference) domain.Reference {
	switch r.Kind {
	case domain.ReferenceTask:
		r.Kind = domain.ReferencePullRequest
	case domain.ReferencePullRequest:
		r.Kind = domain.ReferenceTask
	}
	return r
}

// handleDecisionSuggest answers `decision link --suggest [<id>]`.
func handleDecisionSuggest(ctx context.Context, args []string) {
	// An empty id, such as from an unset variable, must not mean every decision.
	if len(args) > 1 || (len(args) == 1 && (strings.TrimSpace(args[0]) == "" || strings.HasPrefix(args[0], "-"))) {
		exitWithMnemosError(false, NewUserError("usage: decision link --suggest [<decision-id>]"))
		return
	}
	w, err := openWriter(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeWriter(w)
	id := ""
	if len(args) == 1 {
		id = args[0]
	}
	got, err := suggestReferences(ctx, w, id)
	switch {
	case errors.Is(err, domain.ErrDecisionNotFound):
		exitWithMnemosError(false, NewUserError("there is no decision %s", id))
	case err != nil:
		exitWithMnemosError(false, NewSystemError(err, "suggest links"))
	default:
		emitJSON(got)
	}
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
)

// workLookupTimeout bounds one question to GitHub.
const workLookupTimeout = 20 * time.Second

// decisionOffers lists decisions whose work is finished and that have no
// outcome yet. It says nothing about how they turned out: finished work alone
// does not show whether the decision was good.
type decisionOffers struct {
	Offers []decisionOffer `json:"offers"`
	// NotRead is the work whose state could not be read, so nobody takes a
	// short list for a complete one.
	NotRead []unreadWork `json:"not_read"`
	// WithoutLink counts decisions without an outcome that name no task, pull
	// request or commit, so nothing can be offered for them.
	WithoutLink int `json:"without_link"`
	// asked and failed count the references looked at and those of which
	// nothing could be read.
	asked, failed int
}

type decisionOffer struct {
	DecisionID string `json:"decision_id"`
	Statement  string `json:"statement"`
	Reference  string `json:"reference"`
	Seen       string `json:"seen"` // closed | closed as not planned | closed without merging | merged | reopened | released in <tag> | reverted by <pull request or commit>
	At         string `json:"at,omitempty"`
	Command    string `json:"command"`
}

type unreadWork struct {
	Reference string `json:"reference"`
	Reason    string `json:"reason"`
}

// githubWork is the part of GitHub's answer that is read. Pull requests are
// issues there, so one question serves both.
type githubWork struct {
	State       string `json:"state"`
	StateReason string `json:"state_reason"`
	ClosedAt    string `json:"closed_at"`
	PullRequest *struct {
		MergedAt string `json:"merged_at"`
	} `json:"pull_request"`
}

// seen says what happened to the work, empty while it is simply open.
func (g githubWork) seen() (what, at string) {
	switch {
	case g.PullRequest != nil && g.PullRequest.MergedAt != "":
		return "merged", g.PullRequest.MergedAt
	case g.State == "closed" && g.PullRequest != nil:
		return "closed without merging", g.ClosedAt
	case g.State == "closed" && g.StateReason == "not_planned":
		return "closed as not planned", g.ClosedAt
	case g.State == "closed":
		return "closed", g.ClosedAt
	case g.StateReason == "reopened":
		return "reopened", ""
	}
	return "", ""
}

// githubAsk returns GitHub's answer to one REST path.
type githubAsk func(ctx context.Context, path string) ([]byte, error)

// askGitHub asks through the person's own gh.
func askGitHub(ctx context.Context, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, workLookupTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", path) //nolint:gosec // G204: built from references in GitHub's exact form and escaped tag names
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("no answer within %s", workLookupTimeout)
	case err != nil:
		if line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n"); line != "" {
			return nil, errors.New(line)
		}
		return nil, err
	}
	return out, nil
}

// answerOf asks and reads the answer into v.
func answerOf(ctx context.Context, ask githubAsk, path string, v any) error {
	out, err := ask(ctx, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, v); err != nil {
		return errors.New("gh gave an answer that cannot be read")
	}
	return nil
}

// splitNumber reads owner/repo#number, in the exact form the store accepts.
func splitNumber(ref string) (repo, number string, err error) {
	repo, number, ok := strings.Cut(ref, "#")
	if _, name, _ := strings.Cut(repo, "/"); !ok || name == "." || name == ".." {
		return "", "", fmt.Errorf("%s names no repository on GitHub", ref)
	}
	return repo, number, nil
}

// readGitHubWork reads an issue or pull request. ref is owner/repo#n.
func readGitHubWork(ctx context.Context, ask githubAsk, ref string) (githubWork, error) {
	repo, number, err := splitNumber(ref)
	if err != nil {
		return githubWork{}, err
	}
	var work githubWork
	out, err := ask(ctx, "repos/"+repo+"/issues/"+number)
	if err != nil {
		return githubWork{}, err
	}
	if err := json.Unmarshal(out, &work); err != nil || (work.State != "open" && work.State != "closed") {
		return githubWork{}, errors.New("gh gave an answer that is not an issue or pull request")
	}
	return work, nil
}

// seenWork is something that happened to linked work.
type seenWork struct{ what, at string }

// workState is what was found about one reference, and what could not be read.
type workState struct {
	seen   []seenWork
	unread []string
	// failed means the work itself could not be read at all.
	failed bool
}

// findDecisionOffers asks once for every task, pull request and commit that
// somebody gave for a decision without an outcome.
func findDecisionOffers(ctx context.Context, decisions []decisionread.Decision, ask githubAsk) decisionOffers {
	out := decisionOffers{Offers: []decisionOffer{}, NotRead: []unreadWork{}}
	look := lookup{ask: ask, releases: map[string]releaseList{}}
	states := map[string]workState{}
	for _, d := range decisions {
		if d.OutcomeID != "" {
			continue
		}
		linked := false
		for _, r := range d.References {
			kind := domain.ReferenceKind(r.Kind)
			if r.Origin != string(domain.ReferenceGiven) || kind == domain.ReferenceADR {
				continue
			}
			linked = true
			state, asked := states[r.Ref]
			if !asked {
				if kind == domain.ReferenceCommit {
					state = look.commit(ctx, r.Ref)
				} else {
					state = look.numbered(ctx, r.Ref)
				}
				states[r.Ref] = state
				out.asked++
				if state.failed {
					out.failed++
				}
				for _, reason := range state.unread {
					out.NotRead = append(out.NotRead, unreadWork{Reference: r.Ref, Reason: reason})
				}
			}
			for _, w := range state.seen {
				out.Offers = append(out.Offers, decisionOffer{
					DecisionID: d.ID, Statement: d.Statement, Reference: r.Ref, Seen: w.what, At: w.at,
					Command: "mnemos decision outcome " + d.ID + " --result <success|failure|partial> --notes <what was seen>",
				})
			}
		}
		if !linked {
			out.WithoutLink++
		}
	}
	return out
}

// handleDecisionOffer answers `decision outcome --offer`. It writes nothing. It
// is the only place that opens a reference, and only when a person starts it
// (ADR 0051, section 2).
func handleDecisionOffer(ctx context.Context) {
	conn, err := openConn(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeConn(conn)
	stored, err := conn.Decisions.ListAll(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "list decisions"))
		return
	}
	decisions, err := decisionread.Read(ctx, conn, stored, time.Now().UTC(), nil)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "list decisions"))
		return
	}
	_, noGH := exec.LookPath("gh")
	offers := findDecisionOffers(ctx, decisions, func(ctx context.Context, path string) ([]byte, error) {
		if noGH != nil {
			return nil, errors.New("GitHub's command gh is not installed")
		}
		return askGitHub(ctx, path)
	})
	if offers.asked > 0 && offers.failed == offers.asked {
		first := offers.NotRead[0]
		exitWithMnemosError(false, NewSystemError(errors.New(first.Reason), "could not read any of the %d linked tasks, pull requests and commits with gh, the first is %s", offers.asked, first.Reference))
		return
	}
	emitJSON(offers)
}

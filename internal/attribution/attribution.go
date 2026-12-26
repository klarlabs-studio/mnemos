// Package attribution says who is writing, as far as mnemos can see it (ADR
// 0052, sections 1 and 2). Each entry point builds a [domain.WrittenBy] from
// what it was called with and puts it on the context; the write path reads it
// there. No caller can state it in a request.
package attribution

import (
	"context"
	"strings"

	"go.klarlabs.de/mnemos/internal/auth"
	"go.klarlabs.de/mnemos/internal/domain"
)

type contextKey struct{}

// With returns a context that carries who is writing.
func With(ctx context.Context, by domain.WrittenBy) context.Context {
	return context.WithValue(ctx, contextKey{}, by.OrUnknown())
}

// From returns who is writing. Without an entry point that said so, the
// recorder id is kept and the kind is unknown.
func From(ctx context.Context, recorder string) domain.WrittenBy {
	if by, ok := ctx.Value(contextKey{}).(domain.WrittenBy); ok {
		return by
	}
	return domain.WrittenBy{Kind: domain.WriterUnknown, ID: registered(recorder)}
}

// FromSettings returns who is writing through the Go library: what the context
// says, otherwise the user id the library was configured with.
func FromSettings(ctx context.Context, configuredUser string) domain.WrittenBy {
	by := From(ctx, configuredUser)
	if by.Kind == domain.WriterUnknown && by.ID != "" {
		by.Kind = domain.WriterConfiguredUser
	}
	return by
}

// FromToken names the writer of a REST or gRPC call.
func FromToken(claims auth.Claims) domain.WrittenBy {
	by := domain.WrittenBy{ID: registered(claims.UserID)}
	switch {
	case by.ID == "":
		by.Kind = domain.WriterUnknown
	case claims.Kind == auth.TokenKindUser:
		by.Kind = domain.WriterPerson
	case claims.Kind == auth.TokenKindAgent:
		by.Kind = domain.WriterAgent
	default:
		by.Kind = domain.WriterUnknown
	}
	return by
}

// FromMCP names the writer of an MCP call, which is always an agent. client is
// the name the MCP client gave, claims are nil without a token, and
// configuredUser is the id from the settings of the server's process. getenv
// reads the environment of a server that the agent itself started, and is nil
// for one that serves others.
func FromMCP(client string, claims *auth.Claims, configuredUser string, getenv func(string) string) domain.WrittenBy {
	by := domain.WrittenBy{Kind: domain.WriterAgent, ID: clean(client)}
	if getenv != nil {
		started, session := agentIn(getenv)
		if by.ID == "" {
			by.ID = started
		}
		by.Session = session
	}
	switch {
	case claims == nil:
		by.ForUser = registered(configuredUser)
	case claims.Kind == auth.TokenKindAgent:
		// The token names the registered agent; the client's own name is only
		// what it calls itself.
		if id := registered(claims.UserID); id != "" {
			by.ID = id
		}
	default:
		by.ForUser = registered(claims.UserID)
	}
	return by
}

// FromCLI names who runs the command line. A user id from the settings does not
// prove who is typing, so the result is never a person.
func FromCLI(configuredUser string, getenv func(string) string) domain.WrittenBy {
	user := registered(configuredUser)
	if agent, session := agentIn(getenv); agent != "" {
		return domain.WrittenBy{Kind: domain.WriterAgent, ID: agent, Session: session, ForUser: user}
	}
	by := domain.WrittenBy{Kind: domain.WriterUnknown}
	if user != "" {
		by.Kind, by.ID = domain.WriterConfiguredUser, user
	}
	// A person can work in a supervised session too, so it is noted and makes
	// nobody an agent.
	if session := clean(getenv("NETRUN_SESSION_ID")); session != "" {
		by.Session = "netrun:" + session
	}
	return by
}

// agentSign is a variable an agent sets for the commands it runs.
type agentSign struct {
	name    string
	sign    string
	session string // empty when the agent gives none
}

// agentSigns follows the table of ADR 0052, section 2.
var agentSigns = []agentSign{
	// Seen in a running session.
	{name: "claude-code", sign: "CLAUDECODE", session: "CLAUDE_CODE_SESSION_ID"},
	// Not checked in a running session: named in the installed program.
	{name: "codex", sign: "CODEX_THREAD_ID", session: "CODEX_THREAD_ID"},
	// Not checked in a running session: set in the installed program.
	{name: "opencode", sign: "OPENCODE"},
	// Not checked in a running session: from its documentation.
	{name: "gemini-cli", sign: "GEMINI_CLI", session: "GEMINI_CLI_SESSION_ID"},
	// Not checked: from detection libraries only.
	{name: "cursor", sign: "CURSOR_AGENT"},
}

// agentIn returns the agent whose signs are in the environment. An agent that
// another one started inherits its signs; then all are named and the session is
// left out, since it is not clear which one writes.
func agentIn(getenv func(string) string) (name, session string) {
	var names []string
	for _, agent := range agentSigns {
		if clean(getenv(agent.sign)) == "" {
			continue
		}
		names = append(names, agent.name)
		if agent.session != "" {
			session = clean(getenv(agent.session))
		} else {
			session = ""
		}
	}
	if len(names) == 0 {
		// A proposed common variable; its value is the agent's name.
		return clean(getenv("AI_AGENT")), ""
	}
	if len(names) > 1 {
		session = ""
	}
	return strings.Join(names, "+"), session
}

// registered returns a user's or agent's id, and nothing for a placeholder such
// as <system> or <cli>, which stands for nobody.
func registered(id string) string {
	id = strings.TrimSpace(id)
	if strings.HasPrefix(id, "<") && strings.HasSuffix(id, ">") {
		return ""
	}
	return id
}

// maxNameLength bounds what an unchecked name may put into the store.
const maxNameLength = 200

// clean makes a name that a program gave itself fit for storing and showing on
// one line.
func clean(name string) string {
	name = strings.Map(func(r rune) rune {
		if domain.BreaksLine(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, ""))
	name = strings.TrimSpace(name)
	if runes := []rune(name); len(runes) > maxNameLength {
		name = string(runes[:maxNameLength])
	}
	return name
}

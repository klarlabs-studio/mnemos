package attribution_test

import (
	"context"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/attribution"
	"go.klarlabs.de/mnemos/internal/auth"
	"go.klarlabs.de/mnemos/internal/domain"
)

func env(pairs ...string) func(string) string {
	values := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		values[pairs[i]] = pairs[i+1]
	}
	return func(name string) string { return values[name] }
}

func TestFromCLI(t *testing.T) {
	for _, tc := range []struct {
		name string
		user string
		env  func(string) string
		want domain.WrittenBy
	}{
		{"nothing known", "", env(), domain.WrittenBy{Kind: domain.WriterUnknown}},
		{"the placeholder is nobody", domain.SystemUser, env(), domain.WrittenBy{Kind: domain.WriterUnknown}},
		{"a user id in the settings is no person", "usr_1", env(), domain.WrittenBy{Kind: domain.WriterConfiguredUser, ID: "usr_1"}},
		{"claude code", "usr_1", env("CLAUDECODE", "1", "CLAUDE_CODE_SESSION_ID", "s-1"), domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", Session: "s-1", ForUser: "usr_1"}},
		{"codex", "", env("CODEX_THREAD_ID", "t-1"), domain.WrittenBy{Kind: domain.WriterAgent, ID: "codex", Session: "t-1"}},
		{"opencode", "", env("OPENCODE", "1"), domain.WrittenBy{Kind: domain.WriterAgent, ID: "opencode"}},
		{"gemini", "", env("GEMINI_CLI", "1", "GEMINI_CLI_SESSION_ID", "g-1"), domain.WrittenBy{Kind: domain.WriterAgent, ID: "gemini-cli", Session: "g-1"}},
		{"cursor", "", env("CURSOR_AGENT", "1"), domain.WrittenBy{Kind: domain.WriterAgent, ID: "cursor"}},
		{"any other agent", "", env("AI_AGENT", "my-agent"), domain.WrittenBy{Kind: domain.WriterAgent, ID: "my-agent"}},
		{"a known agent goes before the common variable", "", env("AI_AGENT", "x", "OPENCODE", "1"), domain.WrittenBy{Kind: domain.WriterAgent, ID: "opencode"}},
		{"one agent started by another", "", env("CLAUDECODE", "1", "CLAUDE_CODE_SESSION_ID", "s-1", "CODEX_THREAD_ID", "t-1"), domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code+codex"}},
		{"a supervised session makes nobody an agent", "usr_1", env("NETRUN_SESSION_ID", "n-1"), domain.WrittenBy{Kind: domain.WriterConfiguredUser, ID: "usr_1", Session: "netrun:n-1"}},
		{"a supervised session without a user", "", env("NETRUN_SESSION_ID", "n-1"), domain.WrittenBy{Kind: domain.WriterUnknown, Session: "netrun:n-1"}},
		{"an agent in a supervised session keeps its own", "", env("NETRUN_SESSION_ID", "n-1", "CLAUDECODE", "1", "CLAUDE_CODE_SESSION_ID", "s-1"), domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", Session: "s-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := attribution.FromCLI(tc.user, tc.env); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestFromToken(t *testing.T) {
	for _, tc := range []struct {
		name   string
		claims auth.Claims
		want   domain.WrittenBy
	}{
		{"a user's token", auth.Claims{UserID: "usr_1", Kind: auth.TokenKindUser}, domain.WrittenBy{Kind: domain.WriterPerson, ID: "usr_1"}},
		{"an agent's token", auth.Claims{UserID: "agt_1", Kind: auth.TokenKindAgent}, domain.WrittenBy{Kind: domain.WriterAgent, ID: "agt_1"}},
		{"a token of no known kind", auth.Claims{UserID: "usr_1"}, domain.WrittenBy{Kind: domain.WriterUnknown, ID: "usr_1"}},
		{"a token without a subject", auth.Claims{Kind: auth.TokenKindUser}, domain.WrittenBy{Kind: domain.WriterUnknown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := attribution.FromToken(tc.claims); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestFromMCP(t *testing.T) {
	user := &auth.Claims{UserID: "usr_1", Kind: auth.TokenKindUser}
	agent := &auth.Claims{UserID: "agt_1", Kind: auth.TokenKindAgent}
	claude := env("CLAUDECODE", "1", "CLAUDE_CODE_SESSION_ID", "s-1")
	for _, tc := range []struct {
		name   string
		client string
		claims *auth.Claims
		user   string
		env    func(string) string
		want   domain.WrittenBy
	}{
		{"a named client", "claude-code", nil, "", nil, domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code"}},
		{"with a configured user", "claude-code", nil, "usr_1", nil, domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", ForUser: "usr_1"}},
		{"a person's token in an agent's hand", "claude-code", user, "usr_2", nil, domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", ForUser: "usr_1"}},
		{"an agent's token", "claude-code", agent, "usr_2", nil, domain.WrittenBy{Kind: domain.WriterAgent, ID: "agt_1"}},
		{"a client without a name", "", nil, "", nil, domain.WrittenBy{Kind: domain.WriterAgent}},
		{"started by an agent", "", nil, "", claude, domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", Session: "s-1"}},
		{"started by an agent, named client", "claude-code/2", nil, "", claude, domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code/2", Session: "s-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := attribution.FromMCP(tc.client, tc.claims, tc.user, tc.env); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A client chooses its own name, so it can hold anything.
func TestFromMCP_CleansTheClientsName(t *testing.T) {
	got := attribution.FromMCP(" evil\nby:\u202e\u2066\u200b\u2028\u0085 Felix (person)\x1b[2J"+strings.Repeat("ä", 300), nil, "", nil).ID
	if strings.ContainsFunc(got, domain.BreaksLine) || len([]rune(got)) > 200 || !strings.HasPrefix(got, "evilby: Felix (person)[2J") {
		t.Errorf("got %q", got)
	}
}

func TestFrom(t *testing.T) {
	ctx := context.Background()
	if got, want := attribution.From(ctx, "usr_1"), (domain.WrittenBy{Kind: domain.WriterUnknown, ID: "usr_1"}); got != want {
		t.Errorf("without an entry point: got %+v, want %+v", got, want)
	}
	if got := attribution.From(ctx, domain.SystemUser); got.ID != "" {
		t.Errorf("the placeholder is nobody, got %+v", got)
	}
	by := domain.WrittenBy{Kind: domain.WriterPerson, ID: "usr_2"}
	if got := attribution.From(attribution.With(ctx, by), "usr_1"); got != by {
		t.Errorf("got %+v, want %+v", got, by)
	}
}

package main

import (
	"context"
	"encoding/json"
	"testing"

	"go.klarlabs.de/mcp/protocol"
	"go.klarlabs.de/mnemos/internal/attribution"
	"go.klarlabs.de/mnemos/internal/auth"
	"go.klarlabs.de/mnemos/internal/domain"
)

func TestMCPAttribution(t *testing.T) {
	getenv := func(name string) string {
		return map[string]string{"CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": "s-1"}[name]
	}
	const (
		initialize = `{"clientInfo":{"name":"first-client","version":"1"}}`
		plain      = `{"name":"record_decision"}`
		withClient = `{"name":"record_decision","_meta":{"io.modelcontextprotocol/clientInfo":{"name":"this-client"}}}`
	)
	for _, tc := range []struct {
		name       string
		ownProcess bool
		call       string
		claims     *auth.Claims
		want       domain.WrittenBy
	}{
		{"stdio, name from initialize", true, plain, nil, domain.WrittenBy{Kind: domain.WriterAgent, ID: "first-client", Session: "s-1", ForUser: "usr_1"}},
		{"stdio, name in the request", true, withClient, nil, domain.WrittenBy{Kind: domain.WriterAgent, ID: "this-client", Session: "s-1", ForUser: "usr_1"}},
		{"http never takes the name or environment of another client", false, plain, nil, domain.WrittenBy{Kind: domain.WriterAgent, ForUser: "usr_1"}},
		{"http, name in the request", false, withClient, nil, domain.WrittenBy{Kind: domain.WriterAgent, ID: "this-client", ForUser: "usr_1"}},
		{"http, a person's token", false, withClient, &auth.Claims{UserID: "usr_2", Kind: auth.TokenKindUser}, domain.WrittenBy{Kind: domain.WriterAgent, ID: "this-client", ForUser: "usr_2"}},
		{"http, an agent's token", false, withClient, &auth.Claims{UserID: "agt_1", Kind: auth.TokenKindAgent}, domain.WrittenBy{Kind: domain.WriterAgent, ID: "agt_1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got domain.WrittenBy
			handler := mcpAttributionMiddleware("usr_1", tc.ownProcess, getenv)(
				func(ctx context.Context, _ *protocol.Request) (*protocol.Response, error) {
					got = attribution.From(ctx, "")
					return nil, nil
				})
			for _, req := range []*protocol.Request{
				{Method: protocol.MethodInitialize, Params: json.RawMessage(initialize)},
				{Method: protocol.MethodToolsCall, Params: json.RawMessage(tc.call)},
			} {
				if _, err := handler(withClaims(context.Background(), tc.claims), req); err != nil {
					t.Fatal(err)
				}
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

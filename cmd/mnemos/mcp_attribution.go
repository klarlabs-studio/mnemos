package main

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"go.klarlabs.de/mcp/middleware"
	"go.klarlabs.de/mcp/protocol"
	"go.klarlabs.de/mnemos/internal/attribution"
)

// mcpAttributionMiddleware puts on the context who calls a tool: an agent,
// named as its MCP client names itself (ADR 0052).
//
// ownProcess says that the client started this server for itself and talks to
// it over stdio. Only then are the name from its initialize call and the
// environment it handed down its own. An HTTP server has many clients, so
// there a name counts only for the request that carries it.
func mcpAttributionMiddleware(configuredUser string, ownProcess bool, getenv func(string) string) middleware.Middleware {
	var initialized atomic.Value
	if !ownProcess {
		getenv = nil
	}
	return func(next middleware.HandlerFunc) middleware.HandlerFunc {
		return func(ctx context.Context, req *protocol.Request) (*protocol.Response, error) {
			if req == nil {
				return next(ctx, req)
			}
			switch req.Method {
			case protocol.MethodInitialize:
				if ownProcess {
					var params struct {
						ClientInfo mcpClientInfo `json:"clientInfo"`
					}
					if json.Unmarshal(req.Params, &params) == nil {
						initialized.Store(params.ClientInfo.Name)
					}
				}
			case protocol.MethodToolsCall:
				client := mcpClientInRequest(req.Params)
				if client == "" {
					client, _ = initialized.Load().(string)
				}
				claims, _ := claimsFromContext(ctx)
				ctx = attribution.With(ctx, attribution.FromMCP(client, claims, configuredUser, getenv))
			}
			return next(ctx, req)
		}
	}
}

type mcpClientInfo struct {
	Name string `json:"name"`
}

// mcpClientInRequest returns the client name that newer clients send with
// every request.
func mcpClientInRequest(raw json.RawMessage) string {
	var params struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if json.Unmarshal(raw, &params) != nil {
		return ""
	}
	var info mcpClientInfo
	if json.Unmarshal(params.Meta[protocol.MetaKeyClientInfo], &info) != nil {
		return ""
	}
	return info.Name
}

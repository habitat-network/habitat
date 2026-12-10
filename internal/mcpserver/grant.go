package mcpserver

import (
	"context"
	"log/slog"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/fedsearch"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/search"
)

// This file is the one check every path to a connected server goes through,
// so tools/list, tools/call, call_tool, get_context, resources and prompts
// can't drift apart: a connected server is reached only as the session's
// actor, in its org, and only for what its grant allows. What a grant
// refuses answers as if it didn't exist.

// allowedServers lists s.Actor's connected MCP servers in s.Org (see
// internal/mcpgateway) and keeps those s's grant allows anything of kind on.
// If they can't be listed, that's logged and none are returned, so pear's
// own tools keep working.
//
// s must be bound to an org (see sessionAt): a server's name, which
// namespaces its tools, is only unique within its org.
func allowedServers(
	ctx context.Context,
	servers mcpgateway.ConnectedServers,
	s authn.MCPSession,
	kind scope.MCPKind,
) []*mcpgateway.Server {
	if servers == nil || s.Org == "" {
		return nil
	}
	listed, err := servers.ListConnectedServers(ctx, s.Actor, s.Org)
	if err != nil {
		slog.WarnContext(ctx, "mcp: listing connected servers", "err", err)
		return nil
	}
	var out []*mcpgateway.Server
	for _, server := range listed {
		if grantHas(s.Grant, kind, scope.MCPServerName(server.Name)) {
			out = append(out, server)
		}
	}
	return out
}

// grantHas reports whether g allows anything of kind on server.
func grantHas(g scope.MCPGrant, kind scope.MCPKind, server scope.MCPServerName) bool {
	switch kind {
	case scope.MCPTool:
		return g.HasTools(server)
	case scope.MCPResources:
		return g.AllowsResources(server)
	case scope.MCPPrompts:
		return g.AllowsPrompts(server)
	}
	return false
}

// allowTool reports whether s may list and call server's tool.
func allowTool(s authn.MCPSession, server mcpgateway.ServerName, tool string) bool {
	return s.Grant.AllowsTool(scope.MCPServerName(server), tool)
}

// SearchTools names the connected server and tool behind a federated search
// backend of a connected server, so get_context searches only through tools
// the session may call. *mcpsearch.Registry implements it.
type SearchTools interface {
	// SearchTool is the server and tool behind backend id. ok is false for
	// an id that isn't a connected server's search backend.
	SearchTool(id fedsearch.BackendID) (server mcpgateway.ServerName, tool string, ok bool)
}

// searchFilter keeps the federated search backends s may search: Habitat's
// own records, and a connected server's search backend only when s may call
// its search tool. Any other backend, and every connected server's when tools
// is nil, is dropped.
func searchFilter(s authn.MCPSession, tools SearchTools) fedsearch.Filter {
	return func(id fedsearch.BackendID) bool {
		if id == search.BackendID {
			return true
		}
		if tools == nil {
			return false
		}
		server, tool, ok := tools.SearchTool(id)
		return ok && allowTool(s, server, tool)
	}
}

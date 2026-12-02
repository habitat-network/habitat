package atgrp

import (
	"context"
	"net/url"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/scope"
)

// Habitat's own group configuration methods. A group grants them to a role
// through rpc: permissions, as the spec does for any group-scoped method.
var (
	// MCPConfigureMethods configure the MCP servers a group's members use.
	MCPConfigureMethods = []string{
		"network.habitat.mcp.addServer",
		"network.habitat.mcp.updateServer",
		"network.habitat.mcp.removeServer",
	}
	// ConfigureMethods configure a group's LLM connections and search.
	ConfigureMethods = []string{
		"network.habitat.llm.addConnection",
		"network.habitat.llm.updateConnection",
		"network.habitat.llm.removeConnection",
		"network.habitat.search.listCollections",
		"network.habitat.search.addCollection",
		"network.habitat.search.removeCollection",
	}
)

// RPCPermission is the rpc: permission granting methods at any audience.
func RPCPermission(methods ...string) string {
	query := url.Values{"lxm": methods, "aud": {string(scope.Any)}}
	return "rpc?" + query.Encode()
}

// AllowsMethod reports whether actor's roles in group grant the rpc:
// permission for method. The group account itself holds every permission.
func (s *Store) AllowsMethod(
	ctx context.Context, group, actor syntax.DID, method syntax.NSID,
) (bool, error) {
	access, err := s.LoadAccess(ctx, group, actor)
	if err != nil {
		return false, err
	}
	if !access.Member {
		return false, nil
	}
	return access.Permissions.Allows(scope.RPC{Method: scope.Selector(method), Aud: scope.Any}), nil
}

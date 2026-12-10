package oauthserver

import (
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/scope"
)

// scopeStrategySelf stands in for the granting account when scopes are
// compared: a scope that leaves its authority unset means "self", and both
// sides of a comparison are about the same account, so any fixed DID works.
const scopeStrategySelf = syntax.DID("did:web:self.invalid")

// scopeStrategy reports whether the scopes in haystack together permit
// everything needle does. Scopes are compared by meaning rather than text:
// the group host narrows a session's scopes to its roles (see
// atgrp.AuthorizeGroupScopes), and each narrowed scope must still read as
// within what the client registered, or the session's refresh is refused.
// Scopes the scope package does not handle, such as atproto, match exactly.
// An mcp_* scope is covered by an identical one or by its kind's wildcard
// (mcp_tool:* covers every mcp_tool: scope), which is what an MCP client
// registers (see dynamicClient.GetScopes).
func scopeStrategy(haystack []string, needle string) bool {
	if slices.Contains(haystack, needle) {
		return true
	}
	if mcp, ok, err := scope.ParseMCP(needle); ok {
		wildcard := scope.MCPScope{Kind: mcp.Kind, Server: scope.AnyMCPServer}
		return err == nil && slices.Contains(haystack, wildcard.String())
	}
	wanted, err := scope.Parse(needle, scopeStrategySelf)
	if err != nil {
		return false
	}
	return scope.Granted(haystack, scopeStrategySelf).AllowsAll(wanted)
}

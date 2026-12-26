package scope

import (
	"slices"
	"strings"
)

// MCP is the scope MCP clients request: use of the MCP server.
const MCP = "mcp"

// IsMCP reports whether raw is a scope for the MCP server: [MCP], or one
// naming a tool, resource or prompt. They grant no operation [Parse] knows.
func IsMCP(raw string) bool {
	return raw == MCP ||
		strings.HasPrefix(raw, "mcp_tool:") ||
		strings.HasPrefix(raw, "mcp_res:") ||
		strings.HasPrefix(raw, "mcp_prompt:")
}

// HasMCP reports whether any of scopes is an MCP scope.
func HasMCP(scopes []string) bool {
	return slices.ContainsFunc(scopes, IsMCP)
}

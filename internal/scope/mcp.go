package scope

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// MCPKind is the kind of access an mcp_* scope grants on a connected MCP
// server.
type MCPKind string

const (
	// MCPTool is mcp_tool:, calling tools.
	MCPTool MCPKind = "mcp_tool"
	// MCPResources is mcp_res:, reading resources.
	MCPResources MCPKind = "mcp_res"
	// MCPPrompts is mcp_prompt:, using prompts.
	MCPPrompts MCPKind = "mcp_prompt"
)

// MCPServerName names a connected MCP server in an mcp_* scope.
type MCPServerName string

// AnyMCPServer matches every connected MCP server.
const AnyMCPServer MCPServerName = "*"

// ErrMalformedMCPScope is returned for an mcp_* scope that does not parse.
var ErrMalformedMCPScope = errors.New("malformed mcp scope")

// mcpServerNamePattern is the server-name pattern of the MCP gateway. It is
// repeated here because this package must not import the gateway.
var mcpServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// MCPScope is one parsed mcp_* scope:
//
//	mcp_tool:*  mcp_tool:<server>?tools=*  mcp_tool:<server>?tools=<a>&tools=<b>
//	mcp_res:*   mcp_res:<server>
//	mcp_prompt:*  mcp_prompt:<server>
type MCPScope struct {
	Kind   MCPKind
	Server MCPServerName
	// Tools are the tools a MCPTool scope names, nil for every tool. It is
	// nil for every other kind and for a server of [AnyMCPServer].
	Tools []string
}

var mcpKinds = []MCPKind{MCPTool, MCPResources, MCPPrompts}

// ParseMCP parses an mcp_* scope. ok is false, with no error, for a scope of
// another family, including the bare "mcp".
func ParseMCP(raw string) (MCPScope, bool, error) {
	for _, kind := range mcpKinds {
		rest, found := strings.CutPrefix(raw, string(kind)+":")
		if !found {
			continue
		}
		s, err := parseMCPBody(kind, rest)
		if err != nil {
			return MCPScope{}, true, fmt.Errorf("%w: %q: %w", ErrMalformedMCPScope, raw, err)
		}
		return s, true, nil
	}
	return MCPScope{}, false, nil
}

func parseMCPBody(kind MCPKind, body string) (MCPScope, error) {
	server, query, hasQuery := strings.Cut(body, "?")
	if server != string(AnyMCPServer) && !mcpServerNamePattern.MatchString(server) {
		return MCPScope{}, errors.New("invalid server name")
	}
	s := MCPScope{Kind: kind, Server: MCPServerName(server)}
	if !hasQuery {
		return s, nil
	}
	if kind != MCPTool {
		return MCPScope{}, errors.New("parameters are only valid on mcp_tool")
	}
	if s.Server == AnyMCPServer {
		return MCPScope{}, errors.New("tools is not valid on a wildcard server")
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return MCPScope{}, err
	}
	for key := range values {
		if key != "tools" {
			return MCPScope{}, fmt.Errorf("unknown parameter %q", key)
		}
	}
	names := values["tools"]
	if len(names) == 0 {
		return MCPScope{}, errors.New("tools names no tool")
	}
	for _, name := range names {
		switch name {
		case "":
			return MCPScope{}, errors.New("empty tool name")
		case "*":
			return s, nil
		}
	}
	slices.Sort(names)
	s.Tools = slices.Compact(names)
	return s, nil
}

// String is the canonical scope: a named server always has an explicit
// tools parameter, and tools are sorted and percent-encoded.
func (s MCPScope) String() string {
	out := string(s.Kind) + ":" + string(s.Server)
	if s.Kind != MCPTool || s.Server == AnyMCPServer {
		return out
	}
	if len(s.Tools) == 0 {
		return out + "?tools=*"
	}
	tools := slices.Clone(s.Tools)
	slices.Sort(tools)
	for i, tool := range tools {
		sep := "&"
		if i == 0 {
			sep = "?"
		}
		out += sep + "tools=" + url.QueryEscape(tool)
	}
	return out
}

// MCPGrant is what a set of granted scopes allows on connected MCP servers.
type MCPGrant struct {
	anyTool      bool
	anyResources bool
	anyPrompts   bool
	allTools     map[MCPServerName]bool
	tools        map[MCPServerName]map[string]bool
	resources    map[MCPServerName]bool
	prompts      map[MCPServerName]bool
}

// GrantedMCP collects the mcp_* scopes among raws, skipping any other scope
// and any malformed one.
func GrantedMCP(raws []string) MCPGrant {
	g := MCPGrant{
		allTools:  map[MCPServerName]bool{},
		tools:     map[MCPServerName]map[string]bool{},
		resources: map[MCPServerName]bool{},
		prompts:   map[MCPServerName]bool{},
	}
	for _, raw := range raws {
		s, ok, err := ParseMCP(raw)
		if !ok || err != nil {
			continue
		}
		switch s.Kind {
		case MCPTool:
			switch {
			case s.Server == AnyMCPServer:
				g.anyTool = true
			case len(s.Tools) == 0:
				g.allTools[s.Server] = true
			default:
				if g.tools[s.Server] == nil {
					g.tools[s.Server] = map[string]bool{}
				}
				for _, tool := range s.Tools {
					g.tools[s.Server][tool] = true
				}
			}
		case MCPResources:
			if s.Server == AnyMCPServer {
				g.anyResources = true
			} else {
				g.resources[s.Server] = true
			}
		case MCPPrompts:
			if s.Server == AnyMCPServer {
				g.anyPrompts = true
			} else {
				g.prompts[s.Server] = true
			}
		}
	}
	return g
}

// AllowsTool is whether the grant lets the caller call tool on server.
func (g MCPGrant) AllowsTool(server MCPServerName, tool string) bool {
	return g.anyTool || g.allTools[server] || g.tools[server][tool]
}

// HasTools is whether the grant lets the caller call at least one tool on
// server.
func (g MCPGrant) HasTools(server MCPServerName) bool {
	return g.anyTool || g.allTools[server] || len(g.tools[server]) > 0
}

// AllowsResources is whether the grant lets the caller read server's
// resources.
func (g MCPGrant) AllowsResources(server MCPServerName) bool {
	return g.anyResources || g.resources[server]
}

// AllowsPrompts is whether the grant lets the caller use server's prompts.
func (g MCPGrant) AllowsPrompts(server MCPServerName) bool {
	return g.anyPrompts || g.prompts[server]
}

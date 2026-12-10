package scope

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseMCP(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    MCPScope
		wantStr string
		wantOK  bool
		wantErr bool
	}{
		{
			"all tools",
			"mcp_tool:*",
			MCPScope{Kind: MCPTool, Server: AnyMCPServer},
			"mcp_tool:*",
			true,
			false,
		},
		{
			"server all tools",
			"mcp_tool:slack?tools=*",
			MCPScope{Kind: MCPTool, Server: "slack"},
			"mcp_tool:slack?tools=*",
			true,
			false,
		},
		{
			"bare server is all tools",
			"mcp_tool:slack",
			MCPScope{Kind: MCPTool, Server: "slack"},
			"mcp_tool:slack?tools=*",
			true,
			false,
		},
		{
			"named tools",
			"mcp_tool:slack?tools=a&tools=b",
			MCPScope{Kind: MCPTool, Server: "slack", Tools: []string{"a", "b"}},
			"mcp_tool:slack?tools=a&tools=b",
			true,
			false,
		},
		{
			"tools sorted",
			"mcp_tool:slack?tools=b&tools=a",
			MCPScope{Kind: MCPTool, Server: "slack", Tools: []string{"a", "b"}},
			"mcp_tool:slack?tools=a&tools=b",
			true,
			false,
		},
		{
			"tool with query syntax",
			"mcp_tool:slack?tools=a%26tools%3Db",
			MCPScope{Kind: MCPTool, Server: "slack", Tools: []string{"a&tools=b"}},
			"mcp_tool:slack?tools=" + url.QueryEscape("a&tools=b"),
			true,
			false,
		},
		{
			"all resources",
			"mcp_res:*",
			MCPScope{Kind: MCPResources, Server: AnyMCPServer},
			"mcp_res:*",
			true,
			false,
		},
		{
			"server resources",
			"mcp_res:slack",
			MCPScope{Kind: MCPResources, Server: "slack"},
			"mcp_res:slack",
			true,
			false,
		},
		{
			"all prompts",
			"mcp_prompt:*",
			MCPScope{Kind: MCPPrompts, Server: AnyMCPServer},
			"mcp_prompt:*",
			true,
			false,
		},
		{
			"server prompts",
			"mcp_prompt:slack",
			MCPScope{Kind: MCPPrompts, Server: "slack"},
			"mcp_prompt:slack",
			true,
			false,
		},
		{"wildcard server with tools", "mcp_tool:*?tools=a", MCPScope{}, "", true, true},
		{"tools on resources", "mcp_res:slack?tools=a", MCPScope{}, "", true, true},
		{"param on prompts", "mcp_prompt:slack?x=a", MCPScope{}, "", true, true},
		{"empty server", "mcp_tool:", MCPScope{}, "", true, true},
		{"bad server name", "mcp_tool:bad name", MCPScope{}, "", true, true},
		{"empty tools", "mcp_tool:slack?tools=", MCPScope{}, "", true, true},
		{"unknown param", "mcp_tool:slack?foo=a", MCPScope{}, "", true, true},
		{"bare mcp", "mcp", MCPScope{}, "", false, false},
		{"atproto", "atproto", MCPScope{}, "", false, false},
		{"space", "space:*", MCPScope{}, "", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok, err := ParseMCP(tt.raw)
			require.Equal(t, tt.wantOK, ok)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if !ok {
				return
			}
			require.Equal(t, tt.want, got)
			require.Equal(t, tt.wantStr, got.String())
			again, ok, err := ParseMCP(got.String())
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, got, again)
		})
	}
}

func TestMCPGrant(t *testing.T) {
	tests := []struct {
		name       string
		raws       []string
		slackA     bool
		slackB     bool
		slackTools bool
		gitTools   bool
		githubTool bool
		slackRes   bool
		slackPromt bool
	}{
		{
			name:       "all tools",
			raws:       []string{"mcp_tool:*"},
			slackA:     true,
			slackB:     true,
			slackTools: true,
			gitTools:   true,
			githubTool: true,
		},
		{
			name:       "one tool",
			raws:       []string{"mcp_tool:slack?tools=a"},
			slackA:     true,
			slackTools: true,
		},
		{
			name:       "tools add up",
			raws:       []string{"mcp_tool:slack?tools=a", "mcp_tool:slack?tools=b"},
			slackA:     true,
			slackB:     true,
			slackTools: true,
		},
		{name: "git is not github", raws: []string{"mcp_tool:git?tools=*"}, gitTools: true},
		{name: "all resources", raws: []string{"mcp_res:*"}, slackRes: true},
		{name: "server prompts", raws: []string{"mcp_prompt:slack"}, slackPromt: true},
		{
			name: "bare mcp and malformed grant nothing",
			raws: []string{"mcp", "mcp_tool:", "atproto"},
		},
		{name: "empty", raws: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := GrantedMCP(tt.raws)
			require.Equal(t, tt.slackA, g.AllowsTool("slack", "a"))
			require.Equal(t, tt.slackB, g.AllowsTool("slack", "b"))
			require.Equal(t, tt.slackTools, g.HasTools("slack"))
			require.Equal(t, tt.gitTools, g.HasTools("git"))
			require.Equal(t, tt.gitTools, g.AllowsTool("git", "x"))
			require.Equal(t, tt.githubTool, g.AllowsTool("github", "x"))
			require.Equal(t, tt.githubTool, g.HasTools("github"))
			require.Equal(t, tt.slackRes, g.AllowsResources("slack"))
			require.Equal(t, tt.slackPromt, g.AllowsPrompts("slack"))
		})
	}
}

func TestDescribeMCP(t *testing.T) {
	descs, _ := Describe([]string{"mcp_tool:slack?tools=a", "mcp_res:*", "mcp_tool:bad name"})
	require.Len(t, descs, 3)
	require.Equal(t, "mcp_tool", descs[0].Resource)
	require.Equal(t, "slack", descs[0].Server)
	require.Equal(t, []string{"a"}, descs[0].Tools)
	require.Equal(t, "mcp_res", descs[1].Resource)
	require.Equal(t, "*", descs[1].Server)
	require.Empty(t, descs[2].Resource)
}

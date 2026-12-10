package mcpserver

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/fedsearch"
	kvtestutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/mcpgateway"
)

// countingBackend is a fedsearch backend that answers with one result titled
// after its id and counts its searches.
type countingBackend struct {
	id    fedsearch.BackendID
	calls atomic.Int32
}

func (b *countingBackend) ID() fedsearch.BackendID { return b.id }
func (b *countingBackend) Kind() fedsearch.Kind    { return "fake" }
func (b *countingBackend) Name() string            { return string(b.id) }

func (b *countingBackend) Search(context.Context, fedsearch.Query) ([]fedsearch.Result, error) {
	b.calls.Add(1)
	return []fedsearch.Result{{Kind: "item", ID: string(b.id), Title: "5 " + string(b.id)}}, nil
}

// countingResolver lists its backends for any caller.
type countingResolver struct{ backends []*countingBackend }

func (r countingResolver) Kind() fedsearch.Kind { return "fake" }

func (r countingResolver) Backends(
	context.Context,
	syntax.DID,
	syntax.DID,
) ([]fedsearch.Backend, error) {
	out := make([]fedsearch.Backend, len(r.backends))
	for i, b := range r.backends {
		out[i] = b
	}
	return out, nil
}

// serverTool names one tool of one connected server.
type serverTool struct {
	server mcpgateway.ServerName
	tool   string
}

// fakeSearchTools knows the search tool behind each MCP backend id.
type fakeSearchTools map[fedsearch.BackendID]serverTool

func (f fakeSearchTools) SearchTool(id fedsearch.BackendID) (mcpgateway.ServerName, string, bool) {
	st, ok := f[id]
	return st.server, st.tool, ok
}

// grantCase is one grant and what it allows of the slack and notion servers,
// which each have the fake server's tools, resources and prompt.
type grantCase struct {
	name   string
	scopes []string
	// tools are the namespaced tools the grant allows.
	tools []string
	// resources and prompts are the servers whose resources and prompts it
	// allows.
	resources []string
	prompts   []string
}

// token is the bearer token that verifies as the case's session.
func (c grantCase) token() string { return strings.ReplaceAll(c.name, " ", "-") }

var grantCases = []grantCase{
	{
		name:      "everything",
		scopes:    []string{"mcp_tool:*", "mcp_res:*", "mcp_prompt:*"},
		tools:     []string{"notion:echo", "notion:ping", "slack:echo", "slack:ping"},
		resources: []string{"notion", "slack"},
		prompts:   []string{"notion", "slack"},
	},
	{
		name:      "slack whole",
		scopes:    []string{"mcp_tool:slack?tools=*", "mcp_res:slack", "mcp_prompt:slack"},
		tools:     []string{"slack:echo", "slack:ping"},
		resources: []string{"slack"},
		prompts:   []string{"slack"},
	},
	{
		name:   "one slack tool",
		scopes: []string{"mcp_tool:slack?tools=ping"},
		tools:  []string{"slack:ping"},
	},
	{
		name:   "slack tools without resources",
		scopes: []string{"mcp_tool:slack?tools=*"},
		tools:  []string{"slack:echo", "slack:ping"},
	},
	{name: "nothing", scopes: []string{"mcp"}},
	{
		name:   "a server no longer connected",
		scopes: []string{"mcp_tool:gone?tools=*", "mcp_res:gone", "mcp_prompt:gone"},
	},
}

var allConnectedTools = []string{"notion:echo", "notion:ping", "slack:echo", "slack:ping"}

// connectedNames are the names in names that are namespaced, those of
// connected servers, sorted.
func connectedNames(names []string) []string {
	var out []string
	for _, name := range names {
		if _, _, ok := splitNamespacedTool(name); ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// namespacedAll is name namespaced by each of servers, sorted.
func namespacedAll(servers []string, name string) []string {
	var out []string
	for _, server := range servers {
		out = append(out, namespaceTool(server, name))
	}
	slices.Sort(out)
	return out
}

// requireSameRPCError requires err to be the JSON-RPC error want is.
func requireSameRPCError(t *testing.T, want, err error) {
	t.Helper()
	require.Error(t, want)
	require.Error(t, err)
	var wantRPC, gotRPC *jsonrpc.Error
	require.True(t, errors.As(want, &wantRPC), "%v", want)
	require.True(t, errors.As(err, &gotRPC), "%v", err)
	require.Equal(t, wantRPC.Code, gotRPC.Code, "%v", err)
}

func TestGrantEnforcement(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")
	servers := newFakeConnectedServers()
	servers.connect(caller, testOrg, "slack", newFakeMCPServer(t).URL, nil)
	servers.connect(caller, testOrg, "notion", newFakeMCPServer(t).URL, nil)

	records := &countingBackend{id: "records"}
	slackSearch := &countingBackend{id: "mcp:slack/messages"}
	notionSearch := &countingBackend{id: "mcp:notion/pages"}
	backends := []*countingBackend{records, slackSearch, notionSearch}
	svc := fedsearch.NewService(
		kvtestutil.NewEncrypted(t),
		[]fedsearch.Resolver{countingResolver{backends: backends}},
	)
	t.Cleanup(svc.Wait)
	searchTools := fakeSearchTools{
		slackSearch.id:  {server: "slack", tool: "ping"},
		notionSearch.id: {server: "notion", tool: "ping"},
	}

	// Bound to a host's access rules, so get_context searches records.
	access := setupHost(t).access
	tokens := fakeTokens{sessions: map[string]authn.MCPSession{}}
	for _, c := range grantCases {
		tokens.sessions[c.token()] = scopedSession(access, caller, testOrg, c.scopes...)
	}
	httpServer := newSessionTestServer(t, tokens, servers, WithSearch(svc, searchTools))

	for _, c := range grantCases {
		t.Run(c.name, func(t *testing.T) {
			session, err := connectAs(t, ctx, httpServer.URL, c.token())
			require.NoError(t, err)
			defer func() { _ = session.Close() }()

			t.Run("tools/list lists only allowed tools", func(t *testing.T) {
				require.Equal(t, c.tools, connectedNames(toolNames(t, session)))
			})

			t.Run("tools/call of a refused tool is an unknown tool", func(t *testing.T) {
				_, unknown := session.CallTool(ctx, &mcp.CallToolParams{Name: "nope:ping"})
				for _, name := range allConnectedTools {
					if slices.Contains(c.tools, name) {
						continue
					}
					_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name})
					requireSameRPCError(t, unknown, err)
					require.ErrorContains(t, err, "unknown tool")
				}
			})

			t.Run("call_tool of a refused tool fails", func(t *testing.T) {
				for _, name := range allConnectedTools {
					args := map[string]any{}
					if strings.HasSuffix(name, ":echo") {
						args["text"] = "hi"
					}
					res, err := session.CallTool(ctx, &mcp.CallToolParams{
						Name:      "call_tool",
						Arguments: map[string]any{"name": name, "arguments": args},
					})
					require.NoError(t, err)
					require.Equal(
						t,
						!slices.Contains(c.tools, name),
						res.IsError,
						"%s: %+v",
						name,
						res,
					)
				}
			})

			t.Run("get_context suggests only allowed tools", func(t *testing.T) {
				out, err := callGetContext(t, session, map[string]any{
					"query": "ping pong echo", "max_tools": maxSuggestedTools,
				})
				require.NoError(t, err)
				var suggested []string
				for _, tool := range out.SuggestedTools {
					suggested = append(suggested, tool.Name)
				}
				slices.Sort(suggested)
				require.Equal(t, c.tools, suggested)
			})

			t.Run("get_context never searches a refused server", func(t *testing.T) {
				for _, b := range backends {
					b.calls.Store(0)
				}
				out, err := callGetContext(t, session, map[string]any{"query": "anything"})
				require.NoError(t, err)
				svc.Wait()
				require.Equal(t, int32(1), records.calls.Load())
				require.Equal(
					t,
					boolCount(slices.Contains(c.tools, "slack:ping")),
					slackSearch.calls.Load(),
				)
				require.Equal(
					t,
					boolCount(slices.Contains(c.tools, "notion:ping")),
					notionSearch.calls.Load(),
				)
				for _, r := range out.Results {
					if st, ok := searchTools[fedsearch.BackendID(r.Source)]; ok {
						require.Contains(t, c.tools, namespaceTool(string(st.server), st.tool))
					}
				}
			})

			t.Run("resources only with mcp_res", func(t *testing.T) {
				listed, err := session.ListResources(ctx, nil)
				require.NoError(t, err)
				var names []string
				for _, r := range listed.Resources {
					names = append(names, r.Name)
				}
				require.Equal(t, namespacedAll(c.resources, "readme"), connectedNames(names))

				templates, err := session.ListResourceTemplates(ctx, nil)
				require.NoError(t, err)
				names = nil
				for _, tmpl := range templates.ResourceTemplates {
					names = append(names, tmpl.Name)
				}
				require.Equal(t, namespacedAll(c.resources, "note"), connectedNames(names))

				_, unknown := session.ReadResource(ctx, &mcp.ReadResourceParams{
					URI: connectedResourceURI("nope", fakeReadmeURI),
				})
				for _, server := range []string{"slack", "notion"} {
					uri := connectedResourceURI(server, fakeReadmeURI)
					read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
					if slices.Contains(c.resources, server) {
						require.NoError(t, err)
						require.Equal(t, fakeReadmeContents, read.Contents[0].Text)
						continue
					}
					requireSameRPCError(t, unknown, err)
				}

				// A server's own URI goes to an allowed server that claims it.
				read, err := session.ReadResource(
					ctx,
					&mcp.ReadResourceParams{URI: "memo://notes/1"},
				)
				if len(c.resources) == 0 {
					_, unclaimed := session.ReadResource(
						ctx,
						&mcp.ReadResourceParams{URI: "other://x"},
					)
					requireSameRPCError(t, unclaimed, err)
				} else {
					require.NoError(t, err)
					require.Equal(t, "note 1", read.Contents[0].Text)
				}
			})

			t.Run("prompts only with mcp_prompt", func(t *testing.T) {
				listed, err := session.ListPrompts(ctx, nil)
				require.NoError(t, err)
				var names []string
				for _, p := range listed.Prompts {
					names = append(names, p.Name)
				}
				require.Equal(t, namespacedAll(c.prompts, fakePromptName), connectedNames(names))

				_, unknown := session.GetPrompt(ctx, &mcp.GetPromptParams{
					Name: "nope:" + fakePromptName,
				})
				for _, server := range []string{"slack", "notion"} {
					_, err := session.GetPrompt(ctx, &mcp.GetPromptParams{
						Name:      namespaceTool(server, fakePromptName),
						Arguments: map[string]string{"name": "Ada"},
					})
					if slices.Contains(c.prompts, server) {
						require.NoError(t, err)
						continue
					}
					requireSameRPCError(t, unknown, err)
				}
			})
		})
	}
}

// A person's own session, bound to no org, is held to its grant like any
// other.
func TestGrantEnforcementPersonalSession(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")
	servers := newFakeConnectedServers()
	servers.connect(caller, testOrg, "slack", newFakeMCPServer(t).URL, nil)
	tokens := fakeTokens{sessions: map[string]authn.MCPSession{
		"granted":   boundSession(caller, "", "mcp_tool:*"),
		"ungranted": boundSession(caller, ""),
	}}
	httpServer := newSessionTestServer(t, tokens, servers)

	for token, want := range map[string][]string{
		"granted":   {"slack:echo", "slack:ping"},
		"ungranted": nil,
	} {
		session, err := connectAs(t, ctx, httpServer.URL, token)
		require.NoError(t, err)
		require.Equal(t, want, connectedNames(toolNames(t, session)), token)
		_ = session.Close()
	}
}

func boolCount(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

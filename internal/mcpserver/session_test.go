package mcpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/fedsearch"
	kvtestutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/scope"
)

// otherOrg is an org other than testOrg, which tokens can be bound to.
const otherOrg = syntax.DID("did:plc:other-org")

// boundSession is an MCP client's session for actor, bound to org and
// granted raws.
func boundSession(actor, org syntax.DID, raws ...string) authn.MCPSession {
	return authn.MCPSession{
		Caller: authn.Account{DID: actor},
		Actor:  actor,
		Org:    org,
		Grant:  scope.GrantedMCP(raws),
		Scopes: raws,
	}
}

// groupSession is group's session, which authorizer authorized: bound to
// group itself.
func groupSession(group, authorizer syntax.DID, raws ...string) authn.MCPSession {
	return authn.MCPSession{
		Caller: authn.GroupSession{Group: group, Authorizer: authorizer},
		Actor:  authorizer,
		Org:    group,
		Grant:  scope.GrantedMCP(raws),
		Scopes: raws,
	}
}

// newSessionTestServer starts pear's MCP server verifying tokens with tokens,
// with servers as the connected servers and opts.
func newSessionTestServer(
	t *testing.T, tokens fakeTokens, servers mcpgateway.ConnectedServers, opts ...Option,
) *httptest.Server {
	t.Helper()
	spacesStore, permStore := setupStores(t)
	srv := New(
		tokens,
		spacesStore,
		enforcerFor(t, spacesStore, permStore),
		servers,
		nil,
		newTestDirectory(),
		"https://habitat.example",
		"https://habitat.example/mcp",
		opts...,
	)
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	return httpServer
}

// initializeBody is a JSON-RPC initialize request.
const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
	`"protocolVersion":"2025-06-18","capabilities":{},` +
	`"clientInfo":{"name":"test","version":"0"}}}`

// initialize sends initialize to the endpoint of org (a DID or handle) with
// authorization as the Authorization header, and returns the response's
// status and WWW-Authenticate challenge.
func initialize(t *testing.T, serverURL, org, authorization string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, serverURL+Path+"/"+org, strings.NewReader(initializeBody),
	)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", authorization)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode, resp.Header.Get("WWW-Authenticate")
}

// metadataURL is the protected resource metadata URL of org's endpoint.
func metadataURL(org string) string {
	return "https://habitat.example" + ProtectedResourceMetadataPath + "/" + org
}

func TestMCPEndpointRefusesOtherOrgsToken(t *testing.T) {
	tokens := fakeTokens{sessions: map[string]authn.MCPSession{
		"other": boundSession("did:plc:caller", otherOrg, "mcp_tool:*"),
	}}
	httpServer := newSessionTestServer(t, tokens, nil)

	for _, org := range []string{testOrg.String(), testOrgHandle.String()} {
		status, challenge := initialize(t, httpServer.URL, org, "Bearer other")
		require.Equal(t, http.StatusUnauthorized, status, org)
		require.Contains(t, challenge, `resource_metadata="`+metadataURL(org)+`"`, org)
		require.Contains(t, challenge, `error="invalid_token"`, org)
	}
}

func TestMCPEndpointAcceptsHandleForBoundOrg(t *testing.T) {
	tokens := fakeTokens{sessions: map[string]authn.MCPSession{
		"bound": boundSession("did:plc:caller", testOrg, "mcp_tool:*"),
	}}
	httpServer := newSessionTestServer(t, tokens, nil)

	for _, org := range []string{testOrg.String(), testOrgHandle.String()} {
		status, _ := initialize(t, httpServer.URL, org, "Bearer bound")
		require.Equal(t, http.StatusOK, status, org)
	}
}

func TestMCPEndpointGroupSessionOwnOrgOnly(t *testing.T) {
	member := syntax.DID("did:plc:member")
	tokens := fakeTokens{sessions: map[string]authn.MCPSession{
		"ours":   groupSession(testOrg, member, "mcp_tool:*"),
		"theirs": groupSession(otherOrg, member, "mcp_tool:*"),
	}}
	httpServer := newSessionTestServer(t, tokens, nil)

	for _, scheme := range []string{"Bearer", "DPoP"} {
		status, _ := initialize(t, httpServer.URL, testOrg.String(), scheme+" ours")
		require.Equal(t, http.StatusOK, status, scheme)

		status, challenge := initialize(t, httpServer.URL, testOrg.String(), scheme+" theirs")
		require.Equal(t, http.StatusUnauthorized, status, scheme)
		require.Contains(t, challenge,
			`resource_metadata="`+metadataURL(testOrg.String())+`"`, scheme)
	}
}

// A token issued to an MCP client before tokens were bound to an org carries
// no org: the verifier refuses it as invalid, and the client is pointed at
// the org's metadata to authorize afresh.
func TestMCPEndpointRefusesUnboundMCPToken(t *testing.T) {
	tokens := fakeTokens{invalid: []string{"unbound-mcp-client"}}
	httpServer := newSessionTestServer(t, tokens, nil)

	status, challenge := initialize(
		t,
		httpServer.URL,
		testOrg.String(),
		"Bearer unbound-mcp-client",
	)
	require.Equal(t, http.StatusUnauthorized, status)
	require.Contains(t, challenge,
		`resource_metadata="`+metadataURL(testOrg.String())+`"`)
}

// A token the verifier denies outright is refused as forbidden, not as
// unauthenticated: authorizing again would not help.
func TestMCPEndpointForbidsDeniedToken(t *testing.T) {
	tokens := fakeTokens{denied: []string{"denied"}}
	httpServer := newSessionTestServer(t, tokens, nil)

	status, _ := initialize(t, httpServer.URL, testOrg.String(), "Bearer denied")
	require.Equal(t, http.StatusForbidden, status)
}

// swappableBearer sends whichever token it currently holds.
type swappableBearer struct{ token string }

func (s *swappableBearer) RoundTrip(req *http.Request) (*http.Response, error) {
	return bearerTransport{token: s.token}.RoundTrip(req)
}

// The grant is read from each request's token, not fixed when the MCP
// session starts: a narrower token on the same session sees less.
func TestMCPGrantReadPerRequest(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")
	fake := newFakeMCPServer(t)
	servers := newFakeConnectedServers()
	servers.connect(caller, testOrg, "github", fake.URL, nil)
	servers.connect(caller, testOrg, "slack", fake.URL, nil)
	githubSearch := &countingBackend{id: "mcp:github/issues"}
	slackSearch := &countingBackend{id: "mcp:slack/messages"}
	svc := fedsearch.NewService(
		kvtestutil.NewEncrypted(t),
		[]fedsearch.Resolver{
			countingResolver{backends: []*countingBackend{githubSearch, slackSearch}},
		},
	)
	t.Cleanup(svc.Wait)
	searchTools := fakeSearchTools{
		githubSearch.id: {server: "github", tool: "ping"},
		slackSearch.id:  {server: "slack", tool: "ping"},
	}
	access := setupHost(t).access
	tokens := fakeTokens{sessions: map[string]authn.MCPSession{
		"wide":   scopedSession(access, caller, testOrg, "mcp_tool:*"),
		"narrow": scopedSession(access, caller, testOrg, "mcp_tool:github?tools=ping"),
	}}
	httpServer := newSessionTestServer(t, tokens, servers, WithSearch(svc, searchTools))

	bearer := &swappableBearer{token: "wide"}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   httpServer.URL + Path + "/" + testOrg.String(),
		HTTPClient: &http.Client{Transport: bearer},
	}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	wide := toolNames(t, session)
	require.Contains(t, wide, "github:ping")
	require.Contains(t, wide, "github:echo")
	require.Contains(t, wide, "slack:ping")

	bearer.token = "narrow"
	narrow := toolNames(t, session)
	require.Contains(t, narrow, "github:ping")
	require.NotContains(t, narrow, "github:echo")
	require.NotContains(t, narrow, "slack:ping")
	require.Contains(t, narrow, "get_record")

	// call_tool and get_context read the narrow token too, not the wide one
	// that opened the MCP session.
	callTool := func(name string) string {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "call_tool", Arguments: map[string]any{
				"name": name, "arguments": map[string]any{"text": "hi"},
			},
		})
		require.NoError(t, err)
		require.True(t, res.IsError, "%s: %+v", name, res)
		return res.Content[0].(*mcp.TextContent).Text
	}
	require.Equal(t, `unknown tool "nope"`, callTool("github:nope"))
	require.Equal(
		t,
		`unknown tool "nope"`,
		strings.Replace(callTool("github:echo"), "echo", "nope", 1),
	)
	require.Equal(t, `no connected app "nope"`, callTool("nope:ping"))
	require.Equal(t, `no connected app "nope"`,
		strings.Replace(callTool("slack:ping"), "slack", "nope", 1))
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "call_tool", Arguments: map[string]any{"name": "github:ping"},
	})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res)

	githubSearch.calls.Store(0)
	slackSearch.calls.Store(0)
	out, err := callGetContext(t, session, map[string]any{
		"query": "ping pong echo", "max_tools": maxSuggestedTools,
	})
	require.NoError(t, err)
	svc.Wait()
	var suggested []string
	for _, tool := range out.SuggestedTools {
		suggested = append(suggested, tool.Name)
	}
	require.Equal(t, []string{"github:ping"}, suggested)
	require.Equal(t, int32(1), githubSearch.calls.Load())
	require.Equal(t, int32(0), slackSearch.calls.Load())
}

// sendOnSession POSTs a tools/list on the MCP session sessionID to the
// endpoint of org, presenting token, and returns the response's status and
// body.
func sendOnSession(
	t *testing.T, serverURL string, org syntax.DID, session *mcp.ClientSession, token string,
) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, serverURL+Path+"/"+org.String(),
		strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/list","params":{}}`),
	)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Mcp-Session-Id", session.ID())
	req.Header.Set("Mcp-Protocol-Version", session.InitializeResult().ProtocolVersion)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

// An MCP session belongs to the org it was opened at: its ID used at another
// org's endpoint is refused, whether the token is bound to that org or to
// none.
func TestMCPEndpointRefusesSessionFromAnotherOrg(t *testing.T) {
	ctx := t.Context()
	caller := syntax.DID("did:plc:caller")
	tokens := fakeTokens{sessions: map[string]authn.MCPSession{
		"ours":   boundSession(caller, testOrg, "mcp_tool:*"),
		"theirs": boundSession(caller, otherOrg, "mcp_tool:*"),
	}}
	httpServer := newSessionTestServer(t, tokens, nil)

	session, err := connectAs(t, ctx, httpServer.URL, "ours")
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	status, body := sendOnSession(t, httpServer.URL, testOrg, session, "ours")
	require.Equal(t, http.StatusOK, status, body)
	require.Contains(t, body, "get_record")

	for _, token := range []string{"theirs", caller.String()} {
		status, body := sendOnSession(t, httpServer.URL, otherOrg, session, token)
		require.NotContains(t, body, "get_record", token)
		if status == http.StatusOK {
			require.Contains(t, body, `"error"`, token)
		}
	}
}

func TestSessionOfReadsTheVerifiedSession(t *testing.T) {
	_, err := ctxSession(t.Context())
	require.ErrorIs(t, err, errNoSession)
	_, err = sessionOf(&mcp.ListToolsRequest{})
	require.ErrorIs(t, err, errNoSession)
}

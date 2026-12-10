package oauthserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/stretchr/testify/require"
)

// fakeConnectedServers is mcpTestDID connected to slack and github in
// mcpTestOrgDID, and to nothing anywhere else.
type fakeConnectedServers struct {
	servers []*mcpgateway.Server
	tools   map[mcpgateway.ServerName][]ToolInfo
	// failTools makes every ListTools fail, as an unreachable server does.
	failTools bool
}

func newFakeConnectedServers() *fakeConnectedServers {
	return &fakeConnectedServers{
		servers: []*mcpgateway.Server{
			{OrgID: mcpTestOrgDID, Name: "slack", Description: "Team chat"},
			{OrgID: mcpTestOrgDID, Name: "github", Description: "Code"},
		},
		tools: map[mcpgateway.ServerName][]ToolInfo{
			"slack": {
				{Name: "a", Description: "Tool a"},
				{Name: "b", Description: "Tool b"},
			},
		},
	}
}

func (f *fakeConnectedServers) ListConnectedServers(
	_ context.Context, did, org syntax.DID,
) ([]*mcpgateway.Server, error) {
	if did != mcpTestDID || org != mcpTestOrgDID {
		return nil, nil
	}
	return f.servers, nil
}

func (f *fakeConnectedServers) ListTools(
	ctx context.Context, did, org syntax.DID, name mcpgateway.ServerName,
) ([]ToolInfo, error) {
	if f.failTools {
		return nil, errors.New("server unreachable")
	}
	servers, _ := f.ListConnectedServers(ctx, did, org)
	if !slices.ContainsFunc(servers, func(s *mcpgateway.Server) bool { return s.Name == name }) {
		return nil, mcpgateway.ErrNotConnected
	}
	return f.tools[name], nil
}

func (ts *mcpTestServer) getJSON(t *testing.T, path string, out any) int {
	t.Helper()
	resp, err := ts.client.Get(ts.http.URL + path)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK {
		require.NoError(t, json.NewDecoder(resp.Body).Decode(out))
	}
	return resp.StatusCode
}

func TestMCPConsentShownWhenNoScopesRequested(t *testing.T) {
	ts := setupMCPTest(t)
	loc := ts.signIn(t, ts.register(t))
	require.Equal(t, consentPath, loc.Path)
}

func TestMCPConsentListsConnectedServers(t *testing.T) {
	ts := setupMCPTest(t)
	ts.signIn(t, ts.register(t))

	var out struct {
		Org struct {
			DID    string `json:"did"`
			Handle string `json:"handle"`
		} `json:"org"`
		Servers []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"servers"`
	}
	require.Equal(t, http.StatusOK, ts.getJSON(t, "/oauth/consent", &out))
	require.Equal(t, mcpTestOrgDID, out.Org.DID)
	require.Equal(t, mcpTestOrgHandle, out.Org.Handle)
	require.Len(t, out.Servers, 2)
	require.Equal(t, "slack", out.Servers[0].Name)
	require.Equal(t, "Team chat", out.Servers[0].Description)
	require.Equal(t, "github", out.Servers[1].Name)
}

func TestMCPConsentTools(t *testing.T) {
	ts := setupMCPTest(t)
	ts.signIn(t, ts.register(t))
	toolsPath := func(server string) string {
		return MCPConsentToolsPath + "?" + url.Values{"server": {server}}.Encode()
	}

	t.Run("a connected server lists its tools", func(t *testing.T) {
		var out struct {
			Tools []ToolInfo `json:"tools"`
		}
		require.Equal(t, http.StatusOK, ts.getJSON(t, toolsPath("slack"), &out))
		require.Equal(t, []ToolInfo{
			{Name: "a", Description: "Tool a"},
			{Name: "b", Description: "Tool b"},
		}, out.Tools)
	})

	t.Run("a server the user isn't connected to is not found", func(t *testing.T) {
		require.Equal(t, http.StatusNotFound, ts.getJSON(t, toolsPath("drive"), nil))
	})

	t.Run("a server that can't be listed is a bad gateway", func(t *testing.T) {
		ts.servers.failTools = true
		defer func() { ts.servers.failTools = false }()
		require.Equal(t, http.StatusBadGateway, ts.getJSON(t, toolsPath("slack"), nil))
	})

	t.Run("it needs the login-proof cookies", func(t *testing.T) {
		anon := &http.Client{Transport: ts.client.Transport}
		resp, err := anon.Get(ts.http.URL + toolsPath("slack"))
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})
}

// consentedScopes signs a fresh client in, consents with scopes, and returns
// the consent response's status and, when it redirected to the client, the
// scopes of the token its code redeems for.
func consentedScopes(t *testing.T, scopes ...string) (int, []string) {
	t.Helper()
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	ts.signIn(t, clientID)
	status, loc := ts.consent(t, scopes...)
	if status != http.StatusSeeOther {
		return status, nil
	}
	code := loc.Query().Get("code")
	require.NotEmpty(t, code, loc.String())
	tok := ts.exchangeCode(t, clientID, code)
	cred, ok, err := ts.ValidateRaw(t.Context(), tok["access_token"].(string))
	require.NoError(t, err)
	require.True(t, ok)
	return status, cred.Scopes
}

func TestMCPConsentPostValidates(t *testing.T) {
	spaceScope := "space:*?authority=" + mcpTestOrgDID + "&action=read"

	t.Run("a chosen tool of a connected server is granted", func(t *testing.T) {
		status, scopes := consentedScopes(t, "mcp_tool:slack?tools=a")
		require.Equal(t, http.StatusSeeOther, status)
		require.Contains(t, scopes, "mcp_tool:slack?tools=a")
		require.Contains(t, scopes, "mcp")
		require.Contains(t, scopes, spaceScope)
	})

	t.Run("a server the user isn't connected to is refused", func(t *testing.T) {
		status, _ := consentedScopes(t, "mcp_tool:unknown?tools=*")
		require.Equal(t, http.StatusBadRequest, status)
	})

	t.Run("a scope that isn't mcp_* is refused", func(t *testing.T) {
		status, _ := consentedScopes(t, "space:*")
		require.Equal(t, http.StatusBadRequest, status)
	})

	t.Run("a malformed mcp_* scope is refused", func(t *testing.T) {
		status, _ := consentedScopes(t, "mcp_res:slack?tools=a")
		require.Equal(t, http.StatusBadRequest, status)
	})

	t.Run("no scope grants no mcp_* scopes", func(t *testing.T) {
		status, scopes := consentedScopes(t)
		require.Equal(t, http.StatusSeeOther, status)
		require.Contains(t, scopes, "mcp")
		require.Contains(t, scopes, spaceScope)
		for _, s := range scopes {
			require.False(t, strings.HasPrefix(s, "mcp_"), s)
		}
	})
}

func TestGroupConsentKeepsMCPScopes(t *testing.T) {
	o := &OAuthServer{groups: fakeGroups{held: []string{"atproto"}}}
	mcp := []string{"mcp_tool:slack?tools=a", "mcp_res:*"}

	w := httptest.NewRecorder()
	scopes, ok := o.grantableScopes(
		t.Context(), w, testGroup, testMember, append([]string{"atproto", "rpc:b"}, mcp...),
	)
	require.True(t, ok)
	require.ElementsMatch(t, append([]string{"atproto"}, mcp...), scopes)

	w = httptest.NewRecorder()
	scopes, ok = o.grantableScopes(t.Context(), w, testGroup, testMember, mcp)
	require.True(t, ok)
	require.ElementsMatch(t, mcp, scopes)
}

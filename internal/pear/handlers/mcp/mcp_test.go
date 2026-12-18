package mcp_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/mcpgateway/mcpgatewaytest"
	mcphandler "github.com/habitat-network/habitat/internal/pear/handlers/mcp"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

// mcpOAuthCallback plays the authorization server redirecting the member's
// browser back to pear's callback with query, returning the response.
func mcpOAuthCallback(
	ts *handlers_testutil.TestServer,
	query url.Values,
) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodGet, mcpgateway.OAuthCallbackPath+"?"+query.Encode(), http.NoBody,
	)
	mcphandler.OAuthCallback(ts.Services, rec, req)
	return rec
}

// A rejected add tells the admin why, so the app can show it.
func TestServer_AddServerRejectionSaysWhy(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	body, err := json.Marshal(habitat.NetworkHabitatMcpAddServerInput{
		Org: orgDID, Name: "docs", Url: "not-a-url", AuthType: "manual",
	})
	require.NoError(t, err)
	res := client.Do(
		ts.Handler(
			mcphandler.AddServer,
		),
		httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)),
	)
	require.Equal(t, http.StatusBadRequest, res.Code)
	var out struct{ Message string }
	require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
	require.Contains(t, out.Message, "url must be an absolute http or https URL")
}

func TestServer_AddServer(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	fake := mcpgatewaytest.New(t)

	t.Run("requires mcp.configure", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, alice)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var out habitat.NetworkHabitatMcpAddServerOutput
		code := client.Procedure(
			ts.Handler(mcphandler.AddServer),
			habitat.NetworkHabitatMcpAddServerInput{
				Org: orgDID, Name: "Server", Url: fake.URL, AuthType: "oauth",
			},
			&out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})

	t.Run("rejects an invalid url", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var out habitat.NetworkHabitatMcpAddServerOutput
		code := client.Procedure(
			ts.Handler(mcphandler.AddServer),
			habitat.NetworkHabitatMcpAddServerInput{
				Org: orgDID, Name: "docs", Url: "not a url", AuthType: "oauth",
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects an oauth server pear can't register with", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		noDCR := mcpgatewaytest.New(t, mcpgatewaytest.WithoutDCR())
		var out habitat.NetworkHabitatMcpAddServerOutput
		code := client.Procedure(
			ts.Handler(mcphandler.AddServer),
			habitat.NetworkHabitatMcpAddServerInput{
				Org: orgDID, Name: "Linear", Url: noDCR.URL, AuthType: "oauth",
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)

		// It works with a pre-registered client.
		code = client.Procedure(
			ts.Handler(mcphandler.AddServer),
			habitat.NetworkHabitatMcpAddServerInput{
				Org: orgDID, Name: "Linear", Url: noDCR.URL, AuthType: "oauth",
				ClientId: noDCR.RegisterClient(handlers_testutil.MCPOAuthCallbackURL),
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
	})

	t.Run("admin adds an oauth server", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var addOut habitat.NetworkHabitatMcpAddServerOutput
		code := client.Procedure(
			ts.Handler(mcphandler.AddServer),
			habitat.NetworkHabitatMcpAddServerInput{
				Org: orgDID, Name: "Linear", Url: fake.URL, AuthType: "oauth",
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "Linear", addOut.Server.Name)
		require.Equal(t, "oauth", addOut.Server.AuthType)
		require.Equal(t, fake.URL, addOut.Server.Url)

		// Nobody is signed in yet.
		servers, err := ts.McpGatewayStore.ListServers(t.Context(), syntax.DID(orgDID), admin)
		require.NoError(t, err)
		require.Len(t, servers, 1)
		require.False(t, servers[0].Connected)
	})

	t.Run("admin adds a manual server", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var addOut habitat.NetworkHabitatMcpAddServerOutput
		code := client.Procedure(
			ts.Handler(mcphandler.AddServer),
			habitat.NetworkHabitatMcpAddServerInput{
				Org: orgDID, Name: "docs", Url: "https://mcp.example.com/mcp", AuthType: "manual",
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "manual", addOut.Server.AuthType)
		servers, err := ts.McpGatewayStore.ListServers(t.Context(), syntax.DID(orgDID), admin)
		require.NoError(t, err)
		require.Len(t, servers, 1)
		require.True(t, servers[0].Connected)
	})
}

func TestServer_ListServersAndAuthorize(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	fake := mcpgatewaytest.New(t)

	t.Run("member lists servers, authorizes and disconnects", func(t *testing.T) {
		adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
		orgDID := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
		handlers_testutil.AdmitToGroup(t, adminTS, orgDID, alice)

		var addOut habitat.NetworkHabitatMcpAddServerOutput
		code := client.Procedure(
			adminTS.Handler(mcphandler.AddServer),
			habitat.NetworkHabitatMcpAddServerInput{
				Org: orgDID, Name: "Linear", Url: fake.URL, AuthType: "oauth",
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, code)

		var listOut habitat.NetworkHabitatMcpListServersOutput
		code = client.Query(
			aliceTS.Handler(mcphandler.ListServers), url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, listOut.Servers, 1)
		require.False(t, listOut.Servers[0].Connected)
		// A custom server has no provider.
		require.Empty(t, listOut.Servers[0].Server.Provider)

		var startOut habitat.NetworkHabitatMcpStartAuthorizationOutput
		code = client.Procedure(
			aliceTS.Handler(mcphandler.StartAuthorization),
			habitat.NetworkHabitatMcpStartAuthorizationInput{Org: orgDID, Id: addOut.Server.Id},
			&startOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.NotEmpty(t, startOut.AuthorizationUrl)

		// Alice approves in her browser, which the authorization server sends
		// back to pear's callback.
		rec := mcpOAuthCallback(aliceTS, fake.Authorize(t, startOut.AuthorizationUrl))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "Connected")

		code = client.Query(
			aliceTS.Handler(mcphandler.ListServers), url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.True(t, listOut.Servers[0].Connected)

		// The admin hasn't connected.
		code = client.Query(
			adminTS.Handler(mcphandler.ListServers), url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.False(t, listOut.Servers[0].Connected)

		var none struct{}
		code = client.Procedure(
			aliceTS.Handler(mcphandler.DisconnectServer),
			habitat.NetworkHabitatMcpDisconnectServerInput{Org: orgDID, Id: addOut.Server.Id},
			&none,
		)
		require.Equal(t, http.StatusOK, code)
		code = client.Procedure(
			aliceTS.Handler(mcphandler.DisconnectServer),
			habitat.NetworkHabitatMcpDisconnectServerInput{Org: orgDID, Id: addOut.Server.Id},
			&none,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("non-member cannot list", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, alice)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var out habitat.NetworkHabitatMcpListServersOutput
		code := client.Query(
			ts.Handler(mcphandler.ListServers), url.Values{"org": []string{orgDID}}, &out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

func TestServer_McpOAuthCallback(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)

	rec := mcpOAuthCallback(ts, url.Values{"error": {"access_denied"}, "state": {"s"}})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "access_denied")

	rec = mcpOAuthCallback(ts, url.Values{"code": {"c"}, "state": {"unknown"}})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "expired")
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
}

func TestServer_StartAuthorization_NotFound(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	var startOut habitat.NetworkHabitatMcpStartAuthorizationOutput
	code := client.Procedure(
		ts.Handler(mcphandler.StartAuthorization),
		habitat.NetworkHabitatMcpStartAuthorizationInput{Org: orgDID, Id: "nonexistent"},
		&startOut,
	)
	require.Equal(t, http.StatusBadRequest, code)
}

func TestServer_RemoveServer(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	fake := mcpgatewaytest.New(t)

	t.Run("admin removes a server", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var addOut habitat.NetworkHabitatMcpAddServerOutput
		code := client.Procedure(
			ts.Handler(mcphandler.AddServer),
			habitat.NetworkHabitatMcpAddServerInput{
				Org: orgDID, Name: "Linear", Url: fake.URL, AuthType: "oauth",
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, code)

		var removeOut struct{}
		code = client.Procedure(
			ts.Handler(mcphandler.RemoveServer),
			habitat.NetworkHabitatMcpRemoveServerInput{Org: orgDID, Id: addOut.Server.Id},
			&removeOut,
		)
		require.Equal(t, http.StatusOK, code)
		servers, err := ts.McpGatewayStore.ListServers(t.Context(), syntax.DID(orgDID), admin)
		require.NoError(t, err)
		require.Empty(t, servers)

		code = client.Procedure(
			ts.Handler(mcphandler.RemoveServer),
			habitat.NetworkHabitatMcpRemoveServerInput{Org: orgDID, Id: addOut.Server.Id},
			&removeOut,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("non-admin cannot remove", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, alice)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var out struct{}
		code := client.Procedure(
			ts.Handler(mcphandler.RemoveServer),
			habitat.NetworkHabitatMcpRemoveServerInput{Org: orgDID, Id: "whatever"},
			&out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

func TestServer_ManualServer(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)

	t.Run("members see it connected, with nothing to authorize", func(t *testing.T) {
		adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
		orgDID := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
		handlers_testutil.AdmitToGroup(t, adminTS, orgDID, alice)

		var addOut habitat.NetworkHabitatMcpAddServerOutput
		code := client.Procedure(
			adminTS.Handler(mcphandler.AddServer),
			habitat.NetworkHabitatMcpAddServerInput{
				Org:      orgDID,
				Name:     "docs",
				Url:      "https://mcp.example.com/mcp",
				AuthType: "manual",
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "manual", addOut.Server.AuthType)

		var listOut habitat.NetworkHabitatMcpListServersOutput
		code = client.Query(
			aliceTS.Handler(mcphandler.ListServers), url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, listOut.Servers, 1)
		require.True(t, listOut.Servers[0].Connected)
		require.Equal(t, "manual", listOut.Servers[0].Server.AuthType)

		var startOut habitat.NetworkHabitatMcpStartAuthorizationOutput
		code = client.Procedure(
			aliceTS.Handler(mcphandler.StartAuthorization),
			habitat.NetworkHabitatMcpStartAuthorizationInput{Org: orgDID, Id: "docs"},
			&startOut,
		)
		require.Equal(t, http.StatusBadRequest, code)

		var updateOut habitat.NetworkHabitatMcpUpdateServerOutput
		code = client.Procedure(
			adminTS.Handler(mcphandler.UpdateServer),
			habitat.NetworkHabitatMcpUpdateServerInput{
				Org: orgDID, Id: "docs", Url: "https://other.example.com/mcp",
			},
			&updateOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "manual", updateOut.Server.AuthType)
		require.Equal(t, "https://other.example.com/mcp", updateOut.Server.Url)

		code = client.Procedure(
			adminTS.Handler(mcphandler.UpdateServer),
			habitat.NetworkHabitatMcpUpdateServerInput{Org: orgDID, Id: "docs", Url: "nope"},
			&updateOut,
		)
		require.Equal(t, http.StatusBadRequest, code)
		code = client.Procedure(
			adminTS.Handler(mcphandler.UpdateServer),
			habitat.NetworkHabitatMcpUpdateServerInput{Org: orgDID, Id: "missing"},
			&updateOut,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_TokenServer(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	orgDID := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	handlers_testutil.AdmitToGroup(t, adminTS, orgDID, alice)

	// GitHub's server needs no OAuth client, since members bring tokens.
	var addOut habitat.NetworkHabitatMcpAddServerOutput
	code := client.Procedure(
		adminTS.Handler(mcphandler.AddServer),
		habitat.NetworkHabitatMcpAddServerInput{Org: orgDID, Name: "github", Preset: "github.com"},
		&addOut,
	)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "token", addOut.Server.AuthType)
	require.Equal(t, "https://api.githubcopilot.com/mcp/", addOut.Server.Url)
	// A provider's server says which provider, however it is named.
	require.Equal(t, "github.com", addOut.Server.Provider)
	var named habitat.NetworkHabitatMcpListServersOutput
	code = client.Query(
		aliceTS.Handler(mcphandler.ListServers), url.Values{"org": []string{orgDID}}, &named,
	)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, named.Servers, 1)
	require.Equal(t, "github.com", named.Servers[0].Server.Provider)
	// The preset is a provider ID: old preset names are unknown, and an org
	// has one server per provider.
	for _, in := range []habitat.NetworkHabitatMcpAddServerInput{
		{Org: orgDID, Name: "gh", Preset: "github"},
		{Org: orgDID, Name: "gh", Preset: "github.com"},
	} {
		var out habitat.NetworkHabitatMcpAddServerOutput
		code = client.Procedure(adminTS.Handler(mcphandler.AddServer), in, &out)
		require.Equal(t, http.StatusBadRequest, code, in.Preset)
	}

	connected := func() bool {
		var listOut habitat.NetworkHabitatMcpListServersOutput
		code := client.Query(
			aliceTS.Handler(mcphandler.ListServers), url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, listOut.Servers, 1)
		return listOut.Servers[0].Connected
	}
	require.False(t, connected())

	// Connecting without a token is refused; with one, it connects with no
	// URL to visit.
	var startOut habitat.NetworkHabitatMcpStartAuthorizationOutput
	code = client.Procedure(
		aliceTS.Handler(mcphandler.StartAuthorization),
		habitat.NetworkHabitatMcpStartAuthorizationInput{Org: orgDID, Id: "github"},
		&startOut,
	)
	require.Equal(t, http.StatusBadRequest, code)
	code = client.Procedure(
		aliceTS.Handler(mcphandler.StartAuthorization),
		habitat.NetworkHabitatMcpStartAuthorizationInput{
			Org: orgDID, Id: "github", Token: "ghp_alice",
		},
		&startOut,
	)
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, startOut.AuthorizationUrl)
	require.True(t, connected())

	code = client.Procedure(
		aliceTS.Handler(mcphandler.DisconnectServer),
		habitat.NetworkHabitatMcpDisconnectServerInput{Org: orgDID, Id: "github"},
		nil,
	)
	require.Equal(t, http.StatusOK, code)
	require.False(t, connected())
}

func TestServer_McpSearch(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	fake := mcpgatewaytest.New(t)
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	orgDID := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	// alice has joined the group, as accepting an invite does.
	handlers_testutil.AdmitToGroup(t, adminTS, orgDID, alice)
	for _, server := range []habitat.NetworkHabitatMcpAddServerInput{
		{Org: orgDID, Name: "Linear", Url: fake.URL, AuthType: "oauth"},
		{Org: orgDID, Name: "docs", Url: "https://mcp.example.com/mcp", AuthType: "manual"},
	} {
		var addOut habitat.NetworkHabitatMcpAddServerOutput
		require.Equal(
			t,
			http.StatusOK,
			client.Procedure(adminTS.Handler(mcphandler.AddServer), server, &addOut),
		)
	}

	t.Run("searches nothing when no backend is searchable", func(t *testing.T) {
		// alice never signed in to the oauth server, and pear knows no search
		// tool for either server, so neither is a backend; search is off, so
		// records aren't either.
		var out habitat.NetworkHabitatMcpSearchOutput
		code := client.Procedure(
			aliceTS.Handler(mcphandler.Search),
			habitat.NetworkHabitatMcpSearchInput{Org: orgDID, Query: "roadmap"},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.Empty(t, out.Results)
		require.Empty(t, out.Backends)
		require.Empty(t, out.Cursor)
		require.Equal(t, "fallback", out.Ranking)
	})

	t.Run("rejects an invalid cursor", func(t *testing.T) {
		var out habitat.NetworkHabitatMcpSearchOutput
		code := client.Procedure(
			aliceTS.Handler(mcphandler.Search),
			habitat.NetworkHabitatMcpSearchInput{Org: orgDID, Cursor: "not-a-cursor"},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects out of range limits and timeouts", func(t *testing.T) {
		for _, input := range []habitat.NetworkHabitatMcpSearchInput{
			{Org: orgDID, Query: "roadmap", Limit: 51},
			{Org: orgDID, Query: "roadmap", TimeoutMs: 30001},
		} {
			var out habitat.NetworkHabitatMcpSearchOutput
			code := client.Procedure(aliceTS.Handler(mcphandler.Search), input, &out)
			require.Equal(t, http.StatusBadRequest, code, "%+v", input)
		}
	})

	t.Run("rejects an empty query", func(t *testing.T) {
		var out habitat.NetworkHabitatMcpSearchOutput
		code := client.Procedure(
			aliceTS.Handler(mcphandler.Search),
			habitat.NetworkHabitatMcpSearchInput{Org: orgDID, Query: " "},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("requires membership", func(t *testing.T) {
		outsider := handlers_testutil.NewServiceAuthServer(t, syntax.DID("did:plc:outsider"))
		var out habitat.NetworkHabitatMcpSearchOutput
		code := client.Procedure(
			outsider.Handler(mcphandler.Search),
			habitat.NetworkHabitatMcpSearchInput{Org: orgDID, Query: "roadmap"},
			&out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

func TestServer_McpDebug(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	fake := mcpgatewaytest.New(t)
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	orgDID := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	// alice has joined the group, as accepting an invite does.
	handlers_testutil.AdmitToGroup(t, adminTS, orgDID, alice)
	var addOut habitat.NetworkHabitatMcpAddServerOutput
	require.Equal(t, http.StatusOK, client.Procedure(
		adminTS.Handler(mcphandler.AddServer),
		habitat.NetworkHabitatMcpAddServerInput{
			Org: orgDID, Name: "Linear", Url: fake.URL, AuthType: "oauth",
		},
		&addOut,
	))

	t.Run("reports a server the caller hasn't signed in to in the output", func(t *testing.T) {
		var out habitat.NetworkHabitatMcpDebugOutput
		code := client.Procedure(
			aliceTS.Handler(mcphandler.Debug),
			habitat.NetworkHabitatMcpDebugInput{Org: orgDID, Id: "Linear", Method: "tools/list"},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.False(t, out.Ok)
		require.Equal(t, "not_connected", out.ErrorKind)
		require.NotEmpty(t, out.Error)
	})

	t.Run("rejects arguments that aren't JSON", func(t *testing.T) {
		var out habitat.NetworkHabitatMcpDebugOutput
		code := client.Procedure(
			aliceTS.Handler(mcphandler.Debug),
			habitat.NetworkHabitatMcpDebugInput{
				Org: orgDID, Id: "Linear", Method: "tools/call", Name: "echo", Arguments: "{nope",
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects an unknown method", func(t *testing.T) {
		var out habitat.NetworkHabitatMcpDebugOutput
		code := client.Procedure(
			aliceTS.Handler(mcphandler.Debug),
			habitat.NetworkHabitatMcpDebugInput{Org: orgDID, Id: "Linear", Method: "bogus"},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("reports an unknown server", func(t *testing.T) {
		var out habitat.NetworkHabitatMcpDebugOutput
		code := client.Procedure(
			aliceTS.Handler(mcphandler.Debug),
			habitat.NetworkHabitatMcpDebugInput{Org: orgDID, Id: "nope", Method: "tools/list"},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("requires membership", func(t *testing.T) {
		outsider := handlers_testutil.NewServiceAuthServer(t, syntax.DID("did:plc:outsider"))
		var out habitat.NetworkHabitatMcpDebugOutput
		code := client.Procedure(
			outsider.Handler(mcphandler.Debug),
			habitat.NetworkHabitatMcpDebugInput{Org: orgDID, Id: "Linear", Method: "tools/list"},
			&out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

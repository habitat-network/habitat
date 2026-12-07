package pearserver_test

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
	"github.com/habitat-network/habitat/internal/mcpgateway/mcpgatewaytest"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/pearserver"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
)

// mcpOAuthCallback plays the authorization server redirecting the member's
// browser back to pear's callback with query, returning the response.
func mcpOAuthCallback(
	ts *pearserver_testutil.TestServer,
	query url.Values,
) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodGet, pearserver.MCPOAuthCallbackPath+"?"+query.Encode(), http.NoBody,
	)
	ts.Server.McpOAuthCallback(rec, req)
	return rec
}

// A rejected add tells the admin why, so the app can show it.
func TestServer_AddServerRejectionSaysWhy(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := newTestServer(t, admin)
	orgDID := newTestGroup(t, ts, "acme", admin)
	body, err := json.Marshal(habitat.McpAddServer_Input{
		Org: orgDID, Name: "docs", Url: opt.String("not-a-url"), AuthType: opt.String("manual"),
	})
	require.NoError(t, err)
	res := client.Do(
		ts.Server.AddServer, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)),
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
		ts := newTestServer(t, alice)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var out habitat.McpAddServer_Output
		code := client.Procedure(
			ts.Server.AddServer,
			habitat.McpAddServer_Input{
				Org:      orgDID,
				Name:     "Server",
				Url:      opt.String(fake.URL),
				AuthType: opt.String("oauth"),
			},
			&out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})

	t.Run("rejects an invalid url", func(t *testing.T) {
		ts := newTestServer(t, admin)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var out habitat.McpAddServer_Output
		code := client.Procedure(
			ts.Server.AddServer,
			habitat.McpAddServer_Input{
				Org:      orgDID,
				Name:     "docs",
				Url:      opt.String("not a url"),
				AuthType: opt.String("oauth"),
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects an oauth server pear can't register with", func(t *testing.T) {
		ts := newTestServer(t, admin)
		orgDID := newTestGroup(t, ts, "acme", admin)
		noDCR := mcpgatewaytest.New(t, mcpgatewaytest.WithoutDCR())
		var out habitat.McpAddServer_Output
		code := client.Procedure(
			ts.Server.AddServer,
			habitat.McpAddServer_Input{
				Org:      orgDID,
				Name:     "Linear",
				Url:      opt.String(noDCR.URL),
				AuthType: opt.String("oauth"),
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)

		// It works with a pre-registered client.
		code = client.Procedure(
			ts.Server.AddServer,
			habitat.McpAddServer_Input{
				Org:      orgDID,
				Name:     "Linear",
				Url:      opt.String(noDCR.URL),
				AuthType: opt.String("oauth"),
				ClientId: opt.String(noDCR.RegisterClient(pearserver_testutil.MCPOAuthCallbackURL)),
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
	})

	t.Run("admin adds an oauth server", func(t *testing.T) {
		ts := newTestServer(t, admin)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var addOut habitat.McpAddServer_Output
		code := client.Procedure(
			ts.Server.AddServer,
			habitat.McpAddServer_Input{
				Org:      orgDID,
				Name:     "Linear",
				Url:      opt.String(fake.URL),
				AuthType: opt.String("oauth"),
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "Linear", addOut.Server.Name)
		require.Equal(t, "oauth", addOut.Server.AuthType)
		require.Equal(t, fake.URL, opt.Val(addOut.Server.Url))

		// Nobody is signed in yet.
		servers, err := ts.McpGatewayStore.ListServers(t.Context(), syntax.DID(orgDID), admin)
		require.NoError(t, err)
		require.Len(t, servers, 1)
		require.False(t, servers[0].Connected)
	})

	t.Run("admin adds a manual server", func(t *testing.T) {
		ts := newTestServer(t, admin)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var addOut habitat.McpAddServer_Output
		code := client.Procedure(
			ts.Server.AddServer,
			habitat.McpAddServer_Input{
				Org:      orgDID,
				Name:     "docs",
				Url:      opt.String("https://mcp.example.com/mcp"),
				AuthType: opt.String("manual"),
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
		adminTS, aliceTS := newSharedTestServers(t)
		orgDID := newTestGroup(t, adminTS, "acme", admin)
		admitToGroup(t, adminTS, orgDID, alice)

		var addOut habitat.McpAddServer_Output
		code := client.Procedure(
			adminTS.Server.AddServer,
			habitat.McpAddServer_Input{
				Org:      orgDID,
				Name:     "Linear",
				Url:      opt.String(fake.URL),
				AuthType: opt.String("oauth"),
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, code)

		var listOut habitat.McpListServers_Output
		code = client.Query(
			aliceTS.Server.ListServers, url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, listOut.Servers, 1)
		require.False(t, listOut.Servers[0].Connected)

		var startOut habitat.McpStartAuthorization_Output
		code = client.Procedure(
			aliceTS.Server.StartAuthorization,
			habitat.McpStartAuthorization_Input{Org: orgDID, Id: addOut.Server.Id},
			&startOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.NotEmpty(t, startOut.AuthorizationUrl)

		// Alice approves in her browser, which the authorization server sends
		// back to pear's callback.
		rec := mcpOAuthCallback(aliceTS, fake.Authorize(t, opt.Val(startOut.AuthorizationUrl)))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "Connected")

		code = client.Query(
			aliceTS.Server.ListServers, url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.True(t, listOut.Servers[0].Connected)

		// The admin hasn't connected.
		code = client.Query(
			adminTS.Server.ListServers, url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.False(t, listOut.Servers[0].Connected)

		var none struct{}
		code = client.Procedure(
			aliceTS.Server.DisconnectServer,
			habitat.McpDisconnectServer_Input{Org: orgDID, Id: addOut.Server.Id},
			&none,
		)
		require.Equal(t, http.StatusOK, code)
		code = client.Procedure(
			aliceTS.Server.DisconnectServer,
			habitat.McpDisconnectServer_Input{Org: orgDID, Id: addOut.Server.Id},
			&none,
		)
		require.Equal(t, http.StatusNotFound, code)
	})

	t.Run("non-member cannot list", func(t *testing.T) {
		ts := newTestServer(t, alice)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var out habitat.McpListServers_Output
		code := client.Query(
			ts.Server.ListServers, url.Values{"org": []string{orgDID}}, &out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

func TestServer_McpOAuthCallback(t *testing.T) {
	ts := newTestServer(t, admin)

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
	ts := newTestServer(t, admin)
	orgDID := newTestGroup(t, ts, "acme", admin)

	var startOut habitat.McpStartAuthorization_Output
	code := client.Procedure(
		ts.Server.StartAuthorization,
		habitat.McpStartAuthorization_Input{Org: orgDID, Id: "nonexistent"},
		&startOut,
	)
	require.Equal(t, http.StatusNotFound, code)
}

func TestServer_RemoveServer(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	fake := mcpgatewaytest.New(t)

	t.Run("admin removes a server", func(t *testing.T) {
		ts := newTestServer(t, admin)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var addOut habitat.McpAddServer_Output
		code := client.Procedure(
			ts.Server.AddServer,
			habitat.McpAddServer_Input{
				Org:      orgDID,
				Name:     "Linear",
				Url:      opt.String(fake.URL),
				AuthType: opt.String("oauth"),
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, code)

		var removeOut struct{}
		code = client.Procedure(
			ts.Server.RemoveServer,
			habitat.McpRemoveServer_Input{Org: orgDID, Id: addOut.Server.Id},
			&removeOut,
		)
		require.Equal(t, http.StatusOK, code)
		servers, err := ts.McpGatewayStore.ListServers(t.Context(), syntax.DID(orgDID), admin)
		require.NoError(t, err)
		require.Empty(t, servers)

		code = client.Procedure(
			ts.Server.RemoveServer,
			habitat.McpRemoveServer_Input{Org: orgDID, Id: addOut.Server.Id},
			&removeOut,
		)
		require.Equal(t, http.StatusNotFound, code)
	})

	t.Run("non-admin cannot remove", func(t *testing.T) {
		ts := newTestServer(t, alice)
		orgDID := newTestGroup(t, ts, "acme", admin)
		var out struct{}
		code := client.Procedure(
			ts.Server.RemoveServer,
			habitat.McpRemoveServer_Input{Org: orgDID, Id: "whatever"},
			&out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

func TestServer_ManualServer(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)

	t.Run("members see it connected, with nothing to authorize", func(t *testing.T) {
		adminTS, aliceTS := newSharedTestServers(t)
		orgDID := newTestGroup(t, adminTS, "acme", admin)
		admitToGroup(t, adminTS, orgDID, alice)

		var addOut habitat.McpAddServer_Output
		code := client.Procedure(
			adminTS.Server.AddServer,
			habitat.McpAddServer_Input{
				Org:      orgDID,
				Name:     "docs",
				Url:      opt.String("https://mcp.example.com/mcp"),
				AuthType: opt.String("manual"),
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "manual", addOut.Server.AuthType)

		var listOut habitat.McpListServers_Output
		code = client.Query(
			aliceTS.Server.ListServers, url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, listOut.Servers, 1)
		require.True(t, listOut.Servers[0].Connected)
		require.Equal(t, "manual", listOut.Servers[0].Server.AuthType)

		var startOut habitat.McpStartAuthorization_Output
		code = client.Procedure(
			aliceTS.Server.StartAuthorization,
			habitat.McpStartAuthorization_Input{Org: orgDID, Id: "docs"},
			&startOut,
		)
		require.Equal(t, http.StatusBadRequest, code)

		var updateOut habitat.McpUpdateServer_Output
		code = client.Procedure(
			adminTS.Server.UpdateServer,
			habitat.McpUpdateServer_Input{
				Org: orgDID, Id: "docs", Url: opt.String("https://other.example.com/mcp"),
			},
			&updateOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "manual", updateOut.Server.AuthType)
		require.Equal(t, "https://other.example.com/mcp", opt.Val(updateOut.Server.Url))

		code = client.Procedure(
			adminTS.Server.UpdateServer,
			habitat.McpUpdateServer_Input{Org: orgDID, Id: "docs", Url: opt.String("nope")},
			&updateOut,
		)
		require.Equal(t, http.StatusBadRequest, code)
		code = client.Procedure(
			adminTS.Server.UpdateServer,
			habitat.McpUpdateServer_Input{Org: orgDID, Id: "missing"},
			&updateOut,
		)
		require.Equal(t, http.StatusNotFound, code)
	})
}

func TestServer_TokenServer(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	adminTS, aliceTS := newSharedTestServers(t)
	orgDID := newTestGroup(t, adminTS, "acme", admin)
	admitToGroup(t, adminTS, orgDID, alice)

	// The GitHub preset needs no OAuth client, since members bring tokens.
	var addOut habitat.McpAddServer_Output
	code := client.Procedure(
		adminTS.Server.AddServer,
		habitat.McpAddServer_Input{Org: orgDID, Name: "github", Preset: opt.String("github")},
		&addOut,
	)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "token", addOut.Server.AuthType)

	connected := func() bool {
		var listOut habitat.McpListServers_Output
		code := client.Query(
			aliceTS.Server.ListServers, url.Values{"org": []string{orgDID}}, &listOut,
		)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, listOut.Servers, 1)
		return listOut.Servers[0].Connected
	}
	require.False(t, connected())

	// Connecting without a token is refused; with one, it connects with no
	// URL to visit.
	var startOut habitat.McpStartAuthorization_Output
	code = client.Procedure(
		aliceTS.Server.StartAuthorization,
		habitat.McpStartAuthorization_Input{Org: orgDID, Id: "github"},
		&startOut,
	)
	require.Equal(t, http.StatusBadRequest, code)
	code = client.Procedure(
		aliceTS.Server.StartAuthorization,
		habitat.McpStartAuthorization_Input{
			Org: orgDID, Id: "github", Token: opt.String("ghp_alice"),
		},
		&startOut,
	)
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, startOut.AuthorizationUrl)
	require.True(t, connected())

	code = client.Procedure(
		aliceTS.Server.DisconnectServer,
		habitat.McpDisconnectServer_Input{Org: orgDID, Id: "github"},
		nil,
	)
	require.Equal(t, http.StatusOK, code)
	require.False(t, connected())
}

func TestServer_McpSearch(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	fake := mcpgatewaytest.New(t)
	adminTS, aliceTS := newSharedTestServers(t)
	orgDID := newTestGroup(t, adminTS, "acme", admin)
	// alice has joined the group, as accepting an invite does.
	admitToGroup(t, adminTS, orgDID, alice)
	for _, server := range []habitat.McpAddServer_Input{
		{Org: orgDID, Name: "Linear", Url: opt.String(fake.URL), AuthType: opt.String("oauth")},
		{Org: orgDID, Name: "docs", Url: opt.String("https://mcp.example.com/mcp"), AuthType: opt.String("manual")},
	} {
		var addOut habitat.McpAddServer_Output
		require.Equal(t, http.StatusOK, client.Procedure(adminTS.Server.AddServer, server, &addOut))
	}

	t.Run("searches nothing when no backend is searchable", func(t *testing.T) {
		// alice never signed in to the oauth server, and pear knows no search
		// tool for either server, so neither is a backend; search is off, so
		// records aren't either.
		var out habitat.McpSearch_Output
		code := client.Procedure(
			aliceTS.Server.McpSearch,
			habitat.McpSearch_Input{Org: orgDID, Query: opt.String("roadmap")},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.Empty(t, out.Results)
		require.Empty(t, out.Backends)
		require.Empty(t, out.Cursor)
		require.Equal(t, "fallback", out.Ranking)
	})

	t.Run("rejects an invalid cursor", func(t *testing.T) {
		var out habitat.McpSearch_Output
		code := client.Procedure(
			aliceTS.Server.McpSearch,
			habitat.McpSearch_Input{Org: orgDID, Cursor: opt.String("not-a-cursor")},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects out of range limits and timeouts", func(t *testing.T) {
		for _, input := range []habitat.McpSearch_Input{
			{Org: orgDID, Query: opt.String("roadmap"), Limit: opt.NonZero[int64](51)},
			{Org: orgDID, Query: opt.String("roadmap"), TimeoutMs: opt.NonZero[int64](30001)},
		} {
			var out habitat.McpSearch_Output
			code := client.Procedure(aliceTS.Server.McpSearch, input, &out)
			require.Equal(t, http.StatusBadRequest, code, "%+v", input)
		}
	})

	t.Run("rejects an empty query", func(t *testing.T) {
		var out habitat.McpSearch_Output
		code := client.Procedure(
			aliceTS.Server.McpSearch,
			habitat.McpSearch_Input{Org: orgDID, Query: opt.String(" ")},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("requires membership", func(t *testing.T) {
		outsider := newTestServer(t, syntax.DID("did:plc:outsider"))
		var out habitat.McpSearch_Output
		code := client.Procedure(
			outsider.Server.McpSearch,
			habitat.McpSearch_Input{Org: orgDID, Query: opt.String("roadmap")},
			&out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

func TestServer_McpDebug(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	fake := mcpgatewaytest.New(t)
	adminTS, aliceTS := newSharedTestServers(t)
	orgDID := newTestGroup(t, adminTS, "acme", admin)
	// alice has joined the group, as accepting an invite does.
	admitToGroup(t, adminTS, orgDID, alice)
	var addOut habitat.McpAddServer_Output
	require.Equal(t, http.StatusOK, client.Procedure(
		adminTS.Server.AddServer,
		habitat.McpAddServer_Input{
			Org: orgDID, Name: "Linear", Url: opt.String(fake.URL), AuthType: opt.String("oauth"),
		},
		&addOut,
	))

	t.Run("reports a server the caller hasn't signed in to in the output", func(t *testing.T) {
		var out habitat.McpDebug_Output
		code := client.Procedure(
			aliceTS.Server.McpDebug,
			habitat.McpDebug_Input{Org: orgDID, Id: "Linear", Method: "tools/list"},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.False(t, out.Ok)
		require.Equal(t, "not_connected", opt.Val(out.ErrorKind))
		require.NotEmpty(t, out.Error)
	})

	t.Run("rejects arguments that aren't JSON", func(t *testing.T) {
		var out habitat.McpDebug_Output
		code := client.Procedure(
			aliceTS.Server.McpDebug,
			habitat.McpDebug_Input{
				Org:       orgDID,
				Id:        "Linear",
				Method:    "tools/call",
				Name:      opt.String("echo"),
				Arguments: opt.String("{nope"),
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects an unknown method", func(t *testing.T) {
		var out habitat.McpDebug_Output
		code := client.Procedure(
			aliceTS.Server.McpDebug,
			habitat.McpDebug_Input{Org: orgDID, Id: "Linear", Method: "bogus"},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("reports an unknown server", func(t *testing.T) {
		var out habitat.McpDebug_Output
		code := client.Procedure(
			aliceTS.Server.McpDebug,
			habitat.McpDebug_Input{Org: orgDID, Id: "nope", Method: "tools/list"},
			&out,
		)
		require.Equal(t, http.StatusNotFound, code)
	})

	t.Run("requires membership", func(t *testing.T) {
		outsider := newTestServer(t, syntax.DID("did:plc:outsider"))
		var out habitat.McpDebug_Output
		code := client.Procedure(
			outsider.Server.McpDebug,
			habitat.McpDebug_Input{Org: orgDID, Id: "Linear", Method: "tools/list"},
			&out,
		)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

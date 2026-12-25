package credential_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/genericapikey"
	"github.com/habitat-network/habitat/internal/credentials/providers/github"
	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	credhandler "github.com/habitat-network/habitat/internal/pear/handlers/credential"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

var (
	alice = handlers_testutil.Alice
	admin = handlers_testutil.Admin
	bob   = syntax.DID("did:plc:bob")
)

// connectGitHub connects a github.com account for member ("" for the org),
// with the org's client named by client ("" for none).
func connectGitHub(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	org string,
	member syntax.DID,
	name string,
	client credentials.ClientID,
) credentials.Connection {
	t.Helper()
	conn, err := ts.Services.Credentials.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org:      syntax.DID(org),
		Member:   member,
		Provider: github.ID,
		Client:   client,
		Name:     name,
		Actor:    admin,
	}, map[string]string{"apiKey": "ghp_secret"})
	require.NoError(t, err)
	return conn
}

func orgQuery(org string) url.Values { return url.Values{"org": []string{org}} }

func findProvider(
	t *testing.T,
	providers []habitat.NetworkHabitatCredentialListProvidersProvider,
	id credentials.ProviderID,
) (habitat.NetworkHabitatCredentialListProvidersProvider, bool) {
	t.Helper()
	i := slices.IndexFunc(
		providers,
		func(p habitat.NetworkHabitatCredentialListProvidersProvider) bool {
			return p.Id == string(id)
		},
	)
	if i < 0 {
		return habitat.NetworkHabitatCredentialListProvidersProvider{}, false
	}
	return providers[i], true
}

func TestListProviders(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)

	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	var out habitat.NetworkHabitatCredentialListProvidersOutput
	code := client.Query(ts.Handler(credhandler.ListProviders), orgQuery(org), &out)
	require.Equal(t, http.StatusOK, code)

	slack, ok := findProvider(t, out.Providers, "slack.com")
	require.True(t, ok)
	require.Equal(t, "Slack", slack.Name)
	require.Equal(t, "redirect", slack.Connect)
	require.True(t, slack.Mcp)
	gh, ok := findProvider(t, out.Providers, github.ID)
	require.True(t, ok)
	require.Equal(t, "form", gh.Connect)
	require.True(t, gh.Available)
	for _, private := range []credentials.ProviderID{"mcp", genericapikey.ID, "ollama"} {
		_, ok := findProvider(t, out.Providers, private)
		require.False(t, ok, "private provider %s listed", private)
	}
	drive, ok := findProvider(t, out.Providers, google.Drive)
	require.True(t, ok)
	require.False(t, drive.Available)

	// With Habitat's Google client, Drive can be connected.
	configured := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithVerifier(authn.ValidatorMethodServiceAuth,
			&authntest.Verifier{Caller: authn.Service{DID: admin}}),
		handlers_testutil.WithDB(ts.DB), handlers_testutil.WithSpaceStore(ts.SpaceStore),
		handlers_testutil.WithCredentialClients(map[credentials.AppID]credentials.Client{
			google.App: {ID: "habitat-google", Secrets: map[string]string{"client_secret": "s"}},
		}),
	)
	code = client.Query(configured.Handler(credhandler.ListProviders), orgQuery(org), &out)
	require.Equal(t, http.StatusOK, code)
	drive, ok = findProvider(t, out.Providers, google.Drive)
	require.True(t, ok)
	require.True(t, drive.Available)
}

func TestListConnections(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	org := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	handlers_testutil.AdmitToGroup(t, adminTS, org, alice)
	handlers_testutil.AdmitToGroup(t, adminTS, org, bob)
	ctx := t.Context()

	orgClient, err := adminTS.Services.Credentials.PutClient(ctx, syntax.DID(org),
		credentials.NewClient{App: google.App, ClientID: "org-gh", Actor: admin})
	require.NoError(t, err)
	orgConn := connectGitHub(t, adminTS, org, "", "Org GitHub", orgClient.ID)
	aliceConn := connectGitHub(t, adminTS, org, alice, "Alice GitHub", "")
	connectGitHub(t, adminTS, org, bob, "Bob GitHub", "")
	_, err = adminTS.Services.Credentials.ConnectWithForm(ctx, credentials.ConnectInput{
		Org: syntax.DID(org), Provider: genericapikey.ID, Name: "LLM key", Actor: admin,
	}, map[string]string{"host": "api.example.com", "apiKey": "k"})
	require.NoError(t, err)

	var out habitat.NetworkHabitatCredentialListConnectionsOutput
	code := client.Query(aliceTS.Handler(credhandler.ListConnections), orgQuery(org), &out)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out.Connections, 2)
	byID := map[string]habitat.NetworkHabitatCredentialListConnectionsConnection{}
	for _, c := range out.Connections {
		byID[c.Id] = c
	}
	o := byID[string(orgConn.ID)]
	require.Equal(t, "org", o.Owner)
	require.Equal(t, "Org GitHub", o.Name)
	require.Equal(t, string(github.ID), o.Provider)
	require.Equal(t, "active", o.Status)
	require.True(t, o.OwnClient)
	a := byID[string(aliceConn.ID)]
	require.Equal(t, "member", a.Owner)
	require.False(t, a.OwnClient)
}

func disconnect(
	t *testing.T, ts *handlers_testutil.TestServer, org string, id credentials.ConnectionID,
) int {
	t.Helper()
	return httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Handler(credhandler.Disconnect),
		habitat.NetworkHabitatCredentialDisconnectInput{Org: org, Id: string(id)},
		&map[string]any{},
	)
}

func requireGone(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	org string,
	id credentials.ConnectionID,
) {
	t.Helper()
	_, err := ts.Services.Credentials.GetConnection(t.Context(), syntax.DID(org), id)
	require.ErrorIs(t, err, credentials.ErrNotFound)
}

func TestDisconnectOwn(t *testing.T) {
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	org := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	handlers_testutil.AdmitToGroup(t, adminTS, org, alice)
	conn := connectGitHub(t, aliceTS, org, alice, "Mine", "")

	require.Equal(t, http.StatusOK, disconnect(t, aliceTS, org, conn.ID))
	requireGone(t, aliceTS, org, conn.ID)
}

func TestDisconnectOrgNeedsManage(t *testing.T) {
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	org := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	handlers_testutil.AdmitToGroup(t, adminTS, org, alice)
	conn := connectGitHub(t, adminTS, org, "", "Org GitHub", "")

	require.Equal(t, http.StatusForbidden, disconnect(t, aliceTS, org, conn.ID))
	_, err := adminTS.Services.Credentials.GetConnection(t.Context(), syntax.DID(org), conn.ID)
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, disconnect(t, adminTS, org, conn.ID))
	requireGone(t, adminTS, org, conn.ID)
}

func TestDisconnectOtherMembers(t *testing.T) {
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	org := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	handlers_testutil.AdmitToGroup(t, adminTS, org, alice)
	conn := connectGitHub(t, aliceTS, org, alice, "Mine", "")

	// Not even the admin can remove, or learn of, a member's connection.
	require.Equal(t, http.StatusNotFound, disconnect(t, adminTS, org, conn.ID))
	require.Equal(t, http.StatusNotFound, disconnect(t, aliceTS, org, "no-such-id"))
	_, err := aliceTS.Services.Credentials.GetConnection(t.Context(), syntax.DID(org), conn.ID)
	require.NoError(t, err)
}

func TestListClientsNoSecret(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	const secret = "very-secret-client-secret"
	c, err := ts.Services.Credentials.PutClient(t.Context(), syntax.DID(org), credentials.NewClient{
		App:      google.App,
		ClientID: "org-google",
		Secrets:  map[string]string{"client_secret": secret},
		Actor:    admin,
	})
	require.NoError(t, err)

	res := httpx_testutil.NewTestXRPCClient(t).Do(
		ts.Handler(credhandler.ListClients),
		httptest.NewRequest(http.MethodGet, "/?"+orgQuery(org).Encode(), http.NoBody),
	)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.NotContains(t, res.Body.String(), secret)

	var out habitat.NetworkHabitatCredentialListClientsOutput
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		ts.Handler(credhandler.ListClients), orgQuery(org), &out,
	)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out.Clients, 1)
	got := out.Clients[0]
	require.Equal(t, string(c.ID), got.Id)
	require.Equal(t, "google", got.App)
	require.Equal(t, "org-google", got.ClientId)
	require.ElementsMatch(t, []string{
		string(google.Drive), string(google.Calendar), string(google.Mail), string(google.Cloud),
	}, got.Providers)
}

func TestDeleteClientInUse(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	c, err := ts.Services.Credentials.PutClient(t.Context(), syntax.DID(org),
		credentials.NewClient{App: google.App, ClientID: "org-gh", Actor: admin})
	require.NoError(t, err)
	conn := connectGitHub(t, ts, org, "", "Org GitHub", c.ID)
	del := func(id credentials.ClientID) int {
		return client.Procedure(
			ts.Handler(credhandler.DeleteClient),
			habitat.NetworkHabitatCredentialDeleteClientInput{
				Org: org,
				Id:  string(id),
			},
			&map[string]any{},
		)
	}

	require.Equal(t, http.StatusConflict, del(c.ID))
	require.NoError(
		t,
		ts.Services.Credentials.DeleteConnection(t.Context(), syntax.DID(org), conn.ID, admin),
	)
	require.Equal(t, http.StatusOK, del(c.ID))
	require.Equal(t, http.StatusNotFound, del(c.ID))
}

// RequireGroupMethod refuses a member whose roles lack the method; it
// answers 401, as every group method does.
func TestMemberCannotListClients(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	org := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	handlers_testutil.AdmitToGroup(t, adminTS, org, alice)

	var out habitat.NetworkHabitatCredentialListClientsOutput
	code := client.Query(aliceTS.Handler(credhandler.ListClients), orgQuery(org), &out)
	require.Equal(t, http.StatusUnauthorized, code)
	code = client.Procedure(aliceTS.Handler(credhandler.DeleteClient),
		habitat.NetworkHabitatCredentialDeleteClientInput{Org: org, Id: "x"}, &map[string]any{})
	require.Equal(t, http.StatusUnauthorized, code)
}

// A custom MCP server's client row (app "mcp") belongs to the gateway: the
// client XRPCs neither list nor delete it.
func TestClientsHideCustomMCPServerClient(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	c, err := ts.Services.Credentials.PutClient(t.Context(), syntax.DID(org),
		credentials.NewClient{App: "mcp", Name: "srv-1", ClientID: "mcp-client", Actor: admin})
	require.NoError(t, err)

	var out habitat.NetworkHabitatCredentialListClientsOutput
	require.Equal(t, http.StatusOK,
		client.Query(ts.Handler(credhandler.ListClients), orgQuery(org), &out))
	require.Empty(t, out.Clients)

	code := client.Procedure(ts.Handler(credhandler.DeleteClient),
		habitat.NetworkHabitatCredentialDeleteClientInput{Org: org, Id: string(c.ID)},
		&map[string]any{})
	require.Equal(t, http.StatusNotFound, code)
	clients, err := ts.Services.Credentials.ListClients(t.Context(), syntax.DID(org))
	require.NoError(t, err)
	require.Len(t, clients, 1)
}

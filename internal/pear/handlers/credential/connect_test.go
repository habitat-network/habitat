package credential_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/pear/handlers/credential"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

const redirect = "https://app.example.com/connectors/slack/callback"

// startSlack starts connecting a Slack workspace as admin and returns the
// state Slack would send back.
func startSlack(t *testing.T, ts *handlers_testutil.TestServer, org string) string {
	t.Helper()
	return startSlackWith(t, ts, org, "", handlers_testutil.SlackClientID)
}

// startSlackWith starts connecting through integration ("" for pear's app),
// whose client ID is clientID.
func startSlackWith(t *testing.T, ts *handlers_testutil.TestServer, org, integration, clientID string) string {
	t.Helper()
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var started habitat.NetworkHabitatCredentialStartConnectionOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.StartConnection),
		habitat.NetworkHabitatCredentialStartConnectionInput{
			Org: org, Provider: "slack", Name: "Slack", RedirectUri: redirect,
			Integration: integration,
		}, &started))
	u, err := url.Parse(started.AuthorizationUrl)
	require.NoError(t, err)
	require.Equal(t, "slack.com", u.Host)
	require.Equal(t, clientID, u.Query().Get("client_id"))
	require.Equal(t, redirect, u.Query().Get("redirect_uri"))
	return u.Query().Get("state")
}

func TestCredentialConnectSlackThroughRedirect(t *testing.T) {
	ts, src, _, org := setup(t, app)
	state := startSlack(t, ts, org)

	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var done habitat.NetworkHabitatCredentialCompleteConnectionOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.CompleteConnection),
		habitat.NetworkHabitatCredentialCompleteConnectionInput{
			Org: org, Callback: url.Values{"state": {state}, "code": {"good"}}.Encode(),
		}, &done))
	require.Equal(t, "slack", done.Connection.Provider)
	require.Equal(t, "Slack", done.Connection.Name)

	// The app, once granted, calls Slack with the workspace's bot token.
	var none struct{}
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.Grant),
		habitat.NetworkHabitatCredentialGrantInput{
			Org: org, Connection: done.Connection.Id, Consumer: app, Actions: []string{"proxy"},
		}, &none))
	var out habitat.NetworkHabitatCredentialProxyOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.Proxy),
		habitat.NetworkHabitatCredentialProxyInput{
			Connection: done.Connection.Id, Method: "GET", Path: "/api/conversations.list",
		}, &out))
	require.Equal(t, "Bearer xoxb-1", src.lastAuth)

	// The state is used up.
	require.Equal(t, http.StatusBadRequest, xrpc.Procedure(ts.Handler(credential.CompleteConnection),
		habitat.NetworkHabitatCredentialCompleteConnectionInput{
			Org: org, Callback: url.Values{"state": {state}, "code": {"good"}}.Encode(),
		}, &done))
}

func TestCredentialCompleteConnectionRefusesOthersAndBadCallbacks(t *testing.T) {
	ts, _, _, org := setup(t, app)
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var done habitat.NetworkHabitatCredentialCompleteConnectionOutput

	// Someone else cannot finish admin's flow.
	state := startSlack(t, ts, org)
	other := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithDB(ts.DB), handlers_testutil.WithSpaceStore(ts.SpaceStore),
		handlers_testutil.WithVerifier(authn.ValidatorMethodServiceAuth,
			&authntest.Verifier{Caller: authn.Service{DID: "did:plc:someoneelse"}}),
	)
	require.NotEqual(t, http.StatusOK, xrpc.Procedure(other.Handler(credential.CompleteConnection),
		habitat.NetworkHabitatCredentialCompleteConnectionInput{
			Org: org, Callback: url.Values{"state": {state}, "code": {"good"}}.Encode(),
		}, &done))

	for name, callback := range map[string]url.Values{
		"unknown state":   {"state": {"nope"}, "code": {"good"}},
		"slack refused":   {"state": {startSlack(t, ts, org)}, "code": {"bad"}},
		"member declined": {"state": {startSlack(t, ts, org)}, "error": {"access_denied"}},
	} {
		require.Equal(t, http.StatusBadRequest, xrpc.Procedure(ts.Handler(credential.CompleteConnection),
			habitat.NetworkHabitatCredentialCompleteConnectionInput{Org: org, Callback: callback.Encode()},
			&done), name)
	}
}

func TestCredentialConnectThroughTheOrgsOwnSlackApp(t *testing.T) {
	ts, src, _, org := setup(t, app)
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var put habitat.NetworkHabitatCredentialPutIntegrationOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.PutIntegration),
		habitat.NetworkHabitatCredentialPutIntegrationInput{
			Org: org, Provider: "slack", Name: "Our Slack app", ClientId: orgSlackApp,
			Secrets: []habitat.NetworkHabitatCredentialDefsField{
				{Name: "client_secret", Value: "ocs"}, {Name: "signing_secret", Value: "osign"},
			},
		}, &put))
	require.Equal(t, orgSlackApp, put.Integration.ClientId)
	require.True(t, put.Integration.HasSecret)

	state := startSlackWith(t, ts, org, put.Integration.Id, orgSlackApp)
	var done habitat.NetworkHabitatCredentialCompleteConnectionOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.CompleteConnection),
		habitat.NetworkHabitatCredentialCompleteConnectionInput{
			Org: org, Callback: url.Values{"state": {state}, "code": {"good"}}.Encode(),
		}, &done))
	require.Equal(t, "Bearer xoxb-1", func() string {
		var none struct{}
		require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.Grant),
			habitat.NetworkHabitatCredentialGrantInput{
				Org: org, Connection: done.Connection.Id, Consumer: app, Actions: []string{"proxy"},
			}, &none))
		var out habitat.NetworkHabitatCredentialProxyOutput
		require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.Proxy),
			habitat.NetworkHabitatCredentialProxyInput{
				Connection: done.Connection.Id, Method: "GET", Path: "/api/auth.test",
			}, &out))
		return src.lastAuth
	}())

	// An integration's secrets are never listed back.
	var listed habitat.NetworkHabitatCredentialListIntegrationsOutput
	require.Equal(t, http.StatusOK, xrpc.Query(ts.Handler(credential.ListIntegrations),
		url.Values{"org": {org}}, &listed))
	require.Len(t, listed.Integrations, 1)
	require.Equal(t, "Our Slack app", listed.Integrations[0].Name)
}

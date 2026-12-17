package credential_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/pear/handlers/credential"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

// orgSlackAppInput saves the org's own Slack app.
func orgSlackAppInput(org string) habitat.NetworkHabitatCredentialPutIntegrationInput {
	return habitat.NetworkHabitatCredentialPutIntegrationInput{
		Org: org, Provider: "slack.com", Name: "Our Slack app", ClientId: orgSlackApp,
		Secrets: []habitat.NetworkHabitatCredentialDefsField{
			{Name: "client_secret", Value: "ocs"}, {Name: "signing_secret", Value: "osign"},
		},
	}
}

// asMember is a server on e's stores where member calls by service auth.
func asMember(t *testing.T, e *testEnv, member syntax.DID) *handlers_testutil.TestServer {
	t.Helper()
	return handlers_testutil.NewTestServer(t,
		handlers_testutil.WithDB(e.ts.DB), handlers_testutil.WithSpaceStore(e.ts.SpaceStore),
		handlers_testutil.WithVerifier(authn.ValidatorMethodServiceAuth,
			&authntest.Verifier{Caller: authn.Service{DID: member}}),
	)
}

func TestCredentialAppUsesTheOrgsOwnSlackApp(t *testing.T) {
	e := setup(t)
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var put habitat.NetworkHabitatCredentialPutIntegrationOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(e.ts.Handler(credential.PutIntegration),
		orgSlackAppInput(e.org), &put))
	require.Equal(t, orgSlackApp, put.Integration.ClientId)
	require.True(t, put.Integration.HasSecret)

	// Consent connects the workspace through the org's app (pear's own
	// redirect flow, as the member at consent).
	authURL, err := e.ts.Services.Credentials.StartConnection(t.Context(), credentials.ConnectInput{
		Org: syntax.DID(e.org), Provider: "slack.com", Name: "Slack",
		Integration: credentials.IntegrationID(put.Integration.Id), Actor: admin,
	}, "https://pear.example.com/oauth/credential-callback")
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, orgSlackApp, u.Query().Get("client_id"))
	state := u.Query().Get("state")
	conn, err := e.ts.Services.Credentials.CompleteConnection(t.Context(), admin, state,
		url.Values{"state": {state}, "code": {"good"}})
	require.NoError(t, err)

	// The app, holding the Slack scope, calls Slack with the bot token.
	e.as(admin, app, "credential:slack.com?action=proxy&action=verify")
	var out habitat.NetworkHabitatCredentialProxyOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(e.ts.Handler(credential.Proxy),
		habitat.NetworkHabitatCredentialProxyInput{
			Connection: string(conn.ID), Method: "GET", Path: "/api/auth.test",
		}, &out))
	require.Equal(t, "Bearer xoxb-1", e.src.lastAuth)
	listed := e.list(t)
	require.Len(t, listed, 1)
	require.Equal(t, "slack.com", listed[0].Provider)

	// An integration's secrets are never listed back.
	var ins habitat.NetworkHabitatCredentialListIntegrationsOutput
	require.Equal(t, http.StatusOK, xrpc.Query(e.ts.Handler(credential.ListIntegrations),
		url.Values{"org": {e.org}}, &ins))
	require.Len(t, ins.Integrations, 1)
	require.Equal(t, "Our Slack app", ins.Integrations[0].Name)
}

func TestCredentialIntegrationsNeedManage(t *testing.T) {
	e := setup(t)
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var put habitat.NetworkHabitatCredentialPutIntegrationOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(e.ts.Handler(credential.PutIntegration),
		orgSlackAppInput(e.org), &put))

	// Bob's roles don't manage Slack: he can't save the app, and sees none.
	bobTS := asMember(t, e, bob)
	var refused struct{ Error string }
	require.Equal(t, http.StatusUnauthorized, xrpc.Procedure(bobTS.Handler(credential.PutIntegration),
		orgSlackAppInput(e.org), &refused))
	var ins habitat.NetworkHabitatCredentialListIntegrationsOutput
	require.Equal(t, http.StatusOK, xrpc.Query(bobTS.Handler(credential.ListIntegrations),
		url.Values{"org": {e.org}}, &ins))
	require.Empty(t, ins.Integrations)

	// Given manage on Slack, he can.
	require.NoError(t, e.ts.Services.Groups.PutCredentialRolePolicy(t.Context(), syntax.DID(e.org),
		atgrp.MemberRole, []string{"credential:slack.com?action=manage"}))
	require.Equal(t, http.StatusOK, xrpc.Procedure(bobTS.Handler(credential.PutIntegration),
		orgSlackAppInput(e.org), &put))
	require.Equal(t, http.StatusOK, xrpc.Query(bobTS.Handler(credential.ListIntegrations),
		url.Values{"org": {e.org}}, &ins))
	require.Len(t, ins.Integrations, 1)

	// Someone outside the org is refused.
	require.Equal(t, http.StatusUnauthorized, xrpc.Procedure(
		asMember(t, e, "did:plc:stranger").Handler(credential.PutIntegration),
		orgSlackAppInput(e.org), &refused))
}

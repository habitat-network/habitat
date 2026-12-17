package credential_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/pear/handlers/credential"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/scope"
)

const (
	app      = "https://app.example.com/oauth/client-metadata.json"
	otherApp = "https://other.example.com/oauth/client-metadata.json"
	host     = "chat.example.com"
	secret   = "s3cret"
	// orgSlackApp is the client ID of an org's own Slack app.
	orgSlackApp = "org-slack-app"
)

var admin = handlers_testutil.Admin

// source is a fake chat source on TLS, reached as host whatever address
// is dialed. It records the Authorization header it last saw.
type source struct {
	lastAuth string
}

func newSource(t *testing.T) (*source, *http.Client) {
	t.Helper()
	src := &source{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		src.lastAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/oauth.v2.access" {
			// Slack's token endpoint.
			if r.FormValue("code") != "good" || (r.FormValue("client_id") != handlers_testutil.SlackClientID && r.FormValue("client_id") != orgSlackApp) {
				_, _ = w.Write([]byte(`{"ok":false,"error":"invalid_code"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"access_token":"xoxb-1","token_type":"bot",` +
				`"bot_user_id":"UBOT","team":{"id":"T1","name":"Acme"}}`))
			return
		}
		w.Header().Set("Set-Cookie", "session=1")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"path":"` + r.URL.Path + `","q":"` + r.URL.RawQuery + `"}`))
	}))
	t.Cleanup(srv.Close)
	client := srv.Client()
	transport := client.Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com"
	addr := srv.Listener.Addr().String()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	return src, &http.Client{Transport: transport}
}

// setup makes a group with admin as its admin, a server on which admin
// calls by service auth and clientID's app calls as the group's session,
// and a fakechat connection to the fake source granted to app.
func setup(t *testing.T, clientID string) (*handlers_testutil.TestServer, *source, string, string) {
	t.Helper()
	src, client := newSource(t)
	base := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, base, "acme", admin)
	session := authn.GroupSession{
		Group:      syntax.DID(org),
		Authorizer: admin,
		Scopes: scope.Granted([]string{
			"rpc?aud=*&lxm=network.habitat.credential.proxy&lxm=network.habitat.credential.verifyWebhook",
		}, syntax.DID(org)),
		ClientID: clientID,
	}
	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithDB(base.DB), handlers_testutil.WithSpaceStore(base.SpaceStore),
		handlers_testutil.WithCredentialClient(client),
		handlers_testutil.WithVerifier(authn.ValidatorMethodServiceAuth,
			&authntest.Verifier{Caller: authn.Service{DID: admin}}),
		handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth,
			&authntest.Verifier{Caller: session}),
	)

	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var added habitat.NetworkHabitatCredentialAddConnectionOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.AddConnection),
		habitat.NetworkHabitatCredentialAddConnectionInput{
			Org: org, Provider: "fakechat", Name: "chat",
			Fields: []habitat.NetworkHabitatCredentialDefsField{
				{Name: "host", Value: host}, {Name: "apiKey", Value: "k1"},
				{Name: "webhookSecret", Value: secret},
			},
		}, &added))
	var none struct{}
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.Grant),
		habitat.NetworkHabitatCredentialGrantInput{
			Org: org, Connection: added.Connection.Id, Consumer: app,
			Actions: []string{"proxy", "verify"},
		}, &none))
	return ts, src, added.Connection.Id, org
}

func TestCredentialAppUsesGrantedConnection(t *testing.T) {
	ts, src, conn, org := setup(t, app)
	xrpc := httpx_testutil.NewTestXRPCClient(t)

	var out habitat.NetworkHabitatCredentialProxyOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.Proxy),
		habitat.NetworkHabitatCredentialProxyInput{
			Connection: conn, Method: "GET", Path: "/api/users?cursor=2",
		}, &out))
	require.EqualValues(t, http.StatusOK, out.Status)
	require.JSONEq(t, `{"path":"/api/users","q":"cursor=2"}`, out.Body)
	require.Equal(t, "Bearer k1", src.lastAuth)
	for _, h := range out.Headers {
		require.NotEqual(t, "Set-Cookie", http.CanonicalHeaderKey(h.Name))
	}

	body := `{"type":"message.created"}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	var verified habitat.NetworkHabitatCredentialVerifyWebhookOutput
	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.VerifyWebhook),
		habitat.NetworkHabitatCredentialVerifyWebhookInput{
			Connection: conn, Body: body,
			Headers: []habitat.NetworkHabitatCredentialDefsHeader{
				{Name: "X-Fake-Signature", Value: "sha256=" + hex.EncodeToString(mac.Sum(nil))},
			},
		}, &verified))
	require.True(t, verified.Valid)

	require.Equal(t, http.StatusOK, xrpc.Procedure(ts.Handler(credential.VerifyWebhook),
		habitat.NetworkHabitatCredentialVerifyWebhookInput{
			Connection: conn, Body: body + " ",
			Headers: []habitat.NetworkHabitatCredentialDefsHeader{
				{Name: "X-Fake-Signature", Value: "sha256=" + hex.EncodeToString(mac.Sum(nil))},
			},
		}, &verified))
	require.False(t, verified.Valid)

	var listed habitat.NetworkHabitatCredentialListConnectionsOutput
	require.Equal(t, http.StatusOK, xrpc.Query(ts.Handler(credential.ListConnections),
		url.Values{"org": {org}}, &listed))
	require.Len(t, listed.Connections, 1)
	require.Equal(t, "fakechat", listed.Connections[0].Provider)
	require.Len(t, listed.Connections[0].Grants, 1)
	require.Equal(t, app, listed.Connections[0].Grants[0].Consumer)
	require.Equal(t, []string{"proxy", "verify"}, listed.Connections[0].Grants[0].Actions)
}

func TestCredentialProxyRefusesOtherAppsAndCallerCredentials(t *testing.T) {
	ts, src, conn, _ := setup(t, otherApp)
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var out struct{ Error string }
	require.Equal(t, http.StatusBadRequest, xrpc.Procedure(ts.Handler(credential.Proxy),
		habitat.NetworkHabitatCredentialProxyInput{Connection: conn, Method: "GET", Path: "/api/users"},
		&out))
	require.Equal(t, "ConnectionUnavailable", out.Error)
	require.Equal(t, http.StatusBadRequest, xrpc.Procedure(ts.Handler(credential.VerifyWebhook),
		habitat.NetworkHabitatCredentialVerifyWebhookInput{Connection: conn, Body: "{}"},
		&out))
	require.Equal(t, "ConnectionUnavailable", out.Error)
	require.Empty(t, src.lastAuth)
}

func TestCredentialProxyRefusesBadRequests(t *testing.T) {
	ts, src, conn, _ := setup(t, app)
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var out struct{ Error string }
	for name, in := range map[string]habitat.NetworkHabitatCredentialProxyInput{
		"own credential": {Connection: conn, Method: "GET", Path: "/api/users",
			Headers: []habitat.NetworkHabitatCredentialDefsHeader{{Name: "Authorization", Value: "Bearer mine"}}},
		"relative path": {Connection: conn, Method: "GET", Path: "api/users"},
		"other host":    {Connection: conn, Method: "GET", Path: "//evil.example.com/x"},
	} {
		require.Equal(t, http.StatusBadRequest, xrpc.Procedure(ts.Handler(credential.Proxy), in, &out), name)
	}
	require.Empty(t, src.lastAuth)
}

func TestCredentialProxyRefusesAccountSessions(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, admin)
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var out struct{ Error string }
	require.Equal(t, http.StatusUnauthorized, xrpc.Procedure(ts.Handler(credential.Proxy),
		habitat.NetworkHabitatCredentialProxyInput{Connection: "c", Method: "GET", Path: "/"}, &out))
}

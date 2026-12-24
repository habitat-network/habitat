package credential_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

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
	"github.com/habitat-network/habitat/internal/scope"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

const (
	app    = "https://app.example.com/oauth/client-metadata.json"
	host   = "chat.example.com"
	secret = "s3cret"
	// orgSlackApp is the client ID of an org's own Slack app.
	orgSlackApp = "org-slack-app"
)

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
			if r.FormValue("code") != "good" ||
				(r.FormValue("client_id") != handlers_testutil.SlackClientID && r.FormValue("client_id") != orgSlackApp) {
				_, _ = w.Write([]byte(`{"ok":false,"error":"invalid_code"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"access_token":"xoxb-1","token_type":"bot",` +
				`"bot_user_id":"UBOT","team":{"id":"T1","name":"Acme"}}`))
			return
		}
		if r.URL.Path == "/api/file" {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte{0xff, 0x00, 0x80})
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

// fakechat is the test provider's ID, a domain so apps can request it.
const fakechat = "fakechat.test"

// useScope is the credential scope an app asks for to proxy and verify with
// fakechat connections.
const useScope = "credential:" + fakechat + "?action=proxy&action=verify"

// testEnv is a group with admin as its admin and bob as a plain member, a
// fakechat connection to the fake source, and a server on which the app
// calls as the group's org session. The session's scopes and authorizer
// can be changed between calls.
type testEnv struct {
	ts      *handlers_testutil.TestServer
	src     *source
	org     string
	conn    string
	session *authntest.Verifier
}

func setup(t *testing.T) *testEnv {
	t.Helper()
	src, client := newSource(t)
	base := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, base, "acme", admin)
	handlers_testutil.AdmitToGroup(t, base, org, bob)
	session := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithDB(base.DB), handlers_testutil.WithSpaceStore(base.SpaceStore),
		handlers_testutil.WithCredentialClient(client),
		handlers_testutil.WithVerifier(authn.ValidatorMethodServiceAuth,
			&authntest.Verifier{Caller: authn.Service{DID: admin}}),
		handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
	)
	conn, err := ts.Services.Credentials.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: syntax.DID(org), Provider: fakechat, Name: "chat", Actor: admin,
	}, map[string]string{"host": host, "apiKey": "k1", "webhookSecret": secret})
	require.NoError(t, err)
	e := &testEnv{ts: ts, src: src, org: org, conn: string(conn.ID), session: session}
	e.as(admin, app, useScope)
	return e
}

// as makes the app's org session one that authorizer authorized for
// clientID with scopes.
func (e *testEnv) as(authorizer syntax.DID, clientID string, scopes ...string) {
	e.session.Caller = authn.GroupSession{
		Group:      syntax.DID(e.org),
		Authorizer: authorizer,
		Scopes:     scope.Granted(scopes, syntax.DID(e.org)),
		ClientID:   clientID,
	}
}

func (e *testEnv) proxy(t *testing.T) (int, habitat.NetworkHabitatCredentialProxyOutput, string) {
	t.Helper()
	var out habitat.NetworkHabitatCredentialProxyOutput
	var refused struct{ Error string }
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	in := habitat.NetworkHabitatCredentialProxyInput{
		Connection: e.conn, Method: "GET", Path: "/api/users?cursor=2",
	}
	status := xrpc.Procedure(e.ts.Handler(credential.Proxy), in, &out)
	if status != http.StatusOK {
		xrpc.Procedure(e.ts.Handler(credential.Proxy), in, &refused)
	}
	return status, out, refused.Error
}

func (e *testEnv) verify(t *testing.T, body string) (int, bool) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(`{"type":"message.created"}`))
	var out habitat.NetworkHabitatCredentialVerifyWebhookOutput
	status := httpx_testutil.NewTestXRPCClient(t).Procedure(e.ts.Handler(credential.VerifyWebhook),
		habitat.NetworkHabitatCredentialVerifyWebhookInput{
			Connection: e.conn, Body: body,
			Headers: []habitat.NetworkHabitatCredentialDefsHeader{
				{Name: "X-Fake-Signature", Value: "sha256=" + hex.EncodeToString(mac.Sum(nil))},
			},
		}, &out)
	return status, out.Valid
}

func (e *testEnv) list(t *testing.T) []habitat.NetworkHabitatCredentialDefsConnection {
	t.Helper()
	var out habitat.NetworkHabitatCredentialListUsableOutput
	require.Equal(t, http.StatusOK, httpx_testutil.NewTestXRPCClient(t).Query(
		e.ts.Handler(credential.ListUsable), url.Values{}, &out))
	return out.Connections
}

// listOf is the error listing provider's connections answers, or "".
func (e *testEnv) listOf(t *testing.T, provider string) string {
	t.Helper()
	var out struct{ Error string }
	httpx_testutil.NewTestXRPCClient(t).Query(
		e.ts.Handler(credential.ListUsable), url.Values{"provider": {provider}}, &out)
	return out.Error
}

func TestCredentialAppUsesAConnectionItsScopeAllows(t *testing.T) {
	e := setup(t)
	status, out, _ := e.proxy(t)
	require.Equal(t, http.StatusOK, status)
	require.EqualValues(t, http.StatusOK, out.Status)
	require.JSONEq(t, `{"path":"/api/users","q":"cursor=2"}`, out.Body)
	require.Equal(t, "Bearer k1", e.src.lastAuth)
	for _, h := range out.Headers {
		require.NotEqual(t, "Set-Cookie", http.CanonicalHeaderKey(h.Name))
	}

	status, valid := e.verify(t, `{"type":"message.created"}`)
	require.Equal(t, http.StatusOK, status)
	require.True(t, valid)
	status, valid = e.verify(t, `{"type":"message.created"} `)
	require.Equal(t, http.StatusOK, status)
	require.False(t, valid)

	listed := e.list(t)
	require.Len(t, listed, 1)
	require.Equal(t, e.conn, listed[0].Id)
	require.Equal(t, fakechat, listed[0].Provider)
	require.Equal(t, "active", listed[0].Status)
	require.Equal(t, []string{"proxy", "verify"}, listed[0].Actions)
	// Fakechat has no app of Habitat's, and its webhooks name no account.
	require.False(t, listed[0].HabitatApp)
	require.Empty(t, listed[0].WebhookAccount)
}

func TestCredentialUseNeedsTheScope(t *testing.T) {
	e := setup(t)
	// Proxy only: verify is refused and not listed.
	e.as(admin, app, "credential:"+fakechat+"?action=proxy")
	status, _, _ := e.proxy(t)
	require.Equal(t, http.StatusOK, status)
	status, _ = e.verify(t, "{}")
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, []string{"proxy"}, e.list(t)[0].Actions)

	// Another provider's scope, or none: nothing.
	for _, scopes := range [][]string{{"credential:slack.com?action=proxy"}, {}} {
		e.src.lastAuth = ""
		e.as(admin, app, scopes...)
		status, _, code := e.proxy(t)
		require.Equal(t, http.StatusForbidden, status)
		require.Equal(t, "NotAuthorized", code)
		require.Empty(t, e.src.lastAuth)
		require.Empty(t, e.list(t))
		require.Equal(t, "NotAuthorized", e.listOf(t, fakechat))
	}

	// Narrowed at consent to another connection: not this one.
	e.as(admin, app, "credential:"+fakechat+"?action=proxy&connection=other")
	status, _, code := e.proxy(t)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "ConnectionUnavailable", code)
	require.Empty(t, e.list(t))
	require.Empty(t, e.listOf(t, fakechat), "it may use some connection of the provider")
}

func TestCredentialUseFollowsTheAuthorizersRoles(t *testing.T) {
	e := setup(t)
	// Bob's roles hold no credential policy: his session's scope is not enough.
	e.as(bob, app, useScope)
	// The answer is not that of a connection gone: a connector would remove
	// what it mirrored through it.
	status, _, code := e.proxy(t)
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "NotAuthorized", code)
	require.Empty(t, e.list(t))
	require.Equal(t, "NotAuthorized", e.listOf(t, fakechat))

	// Given the provider by a policy on the member role, he is.
	_, _, err := e.ts.SpaceStore.PutRecord(
		t.Context(), atgrp.MembersSpace(syntax.DID(e.org)), syntax.DID(e.org),
		atgrp.CredentialRolePolicyCollection, atgrp.MemberRole,
		spaces_testutil.MustMarshalRecord(t, habitat.NetworkHabitatCredentialRolePolicy{
			Permissions: []string{"credential:" + fakechat + "?action=proxy"},
		}),
	)
	require.NoError(t, err)
	status, _, _ = e.proxy(t)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, []string{"proxy"}, e.list(t)[0].Actions)
	require.Empty(t, e.listOf(t, fakechat))
}

func TestInstallationUsesNamedConnections(t *testing.T) {
	e := setup(t)
	groups, creds := e.ts.Services.Groups, e.ts.Services.Credentials
	group := syntax.DID(e.org)
	named := e.conn
	other, err := creds.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: group, Provider: fakechat, Name: "other", Actor: admin,
	}, map[string]string{"host": host, "apiKey": "k2", "webhookSecret": secret})
	require.NoError(t, err)
	shared := connectChat(t, e.ts, e.org, bob, "bob-key", true)
	unnamed := []string{string(other.ID), string(shared.ID), "missing"}

	// install approves scopes for the app, whose token claims every connection.
	install := func(scopes ...string) {
		t.Helper()
		installed, err := groups.Install(t.Context(), atgrp.InstallInput{
			Group: group, ClientID: app, Scopes: scopes, ApprovedBy: admin, ApprovedAt: time.Now(),
		})
		require.NoError(t, err)
		e.session.Caller = authn.Installation{
			Group: group, ID: installed.ID, ClientID: app,
			Scopes: scope.Granted([]string{useScope}, group),
		}
	}
	requireRefused := func(connection string) {
		t.Helper()
		e.src.lastAuth, e.conn = "", connection
		status, _, code := e.proxy(t)
		require.Equal(t, http.StatusBadRequest, status, connection)
		require.Equal(t, "ConnectionUnavailable", code, connection)
		require.Empty(t, e.src.lastAuth, connection)
	}

	install(useScope + "&connection=" + named)
	listed := e.list(t)
	require.Len(t, listed, 1)
	require.Equal(t, named, listed[0].Id)
	require.Equal(t, []string{"proxy", "verify"}, listed[0].Actions)
	status, _, _ := e.proxy(t)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "Bearer k1", e.src.lastAuth)
	events, err := creds.ListEvents(
		t.Context(), group, credentials.ConnectionID(named), 1, time.Time{})
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, string(credentials.ActionProxy), events[0].Action)
	require.Equal(t, credentials.ConsumerID(app), events[0].Consumer)
	require.Empty(t, events[0].Actor)
	status, valid := e.verify(t, `{"type":"message.created"}`)
	require.Equal(t, http.StatusOK, status)
	require.True(t, valid)
	for _, connection := range unnamed {
		requireRefused(connection)
	}

	// Not even a scope that covers a member's shared connection reaches it.
	for _, scopes := range []string{useScope, useScope + "&connection=" + string(shared.ID)} {
		install(scopes)
		for _, c := range e.list(t) {
			require.Empty(t, c.Member, scopes)
		}
		requireRefused(string(shared.ID))
	}

	// An app that may not act now is told so, not that its connections are gone.
	install(useScope + "&connection=" + named)
	e.conn = named
	require.NoError(t, groups.SetInstallationPaused(t.Context(), group, app, true))
	require.Equal(t, "NotAuthorized", e.listOf(t, ""))
	require.Equal(t, "NotAuthorized", e.listOf(t, fakechat))
	status, _, code := e.proxy(t)
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "NotAuthorized", code)
}

func TestCredentialListUsableOfAProvider(t *testing.T) {
	e := setup(t)
	list := func(provider string) []habitat.NetworkHabitatCredentialDefsConnection {
		var out habitat.NetworkHabitatCredentialListUsableOutput
		require.Equal(t, http.StatusOK, httpx_testutil.NewTestXRPCClient(t).Query(
			e.ts.Handler(credential.ListUsable), url.Values{"provider": {provider}}, &out))
		return out.Connections
	}
	e.as(admin, app, useScope, "credential:slack.com?action=proxy")
	require.Len(t, list(fakechat), 1)
	require.Empty(t, list("slack.com"), "none connected")
	// A provider this pear does not serve has no connections it could use,
	// whatever the scope.
	e.as(admin, app, "credential:gone.example?action=proxy")
	require.Equal(t, "NotAuthorized", e.listOf(t, "gone.example"))
}

func TestCredentialProxyReturnsABinaryBodyAsBase64(t *testing.T) {
	e := setup(t)
	var out habitat.NetworkHabitatCredentialProxyOutput
	status := httpx_testutil.NewTestXRPCClient(t).Procedure(e.ts.Handler(credential.Proxy),
		habitat.NetworkHabitatCredentialProxyInput{
			Connection: e.conn, Method: "GET", Path: "/api/file", ResponseEncoding: "base64",
		}, &out)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "base64", out.Encoding)
	require.Equal(t, "/wCA", out.Body)
}

func TestCredentialProxyReturnsTextByDefault(t *testing.T) {
	e := setup(t)
	status, out, _ := e.proxy(t)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "text", out.Encoding)
	require.JSONEq(t, `{"path":"/api/users","q":"cursor=2"}`, out.Body)
}

func TestCredentialProxyRefusesBadRequests(t *testing.T) {
	e := setup(t)
	ts, src, conn := e.ts, e.src, e.conn
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var out struct{ Error string }
	for name, in := range map[string]habitat.NetworkHabitatCredentialProxyInput{
		"own credential": {Connection: conn, Method: "GET", Path: "/api/users",
			Headers: []habitat.NetworkHabitatCredentialDefsHeader{{Name: "Authorization", Value: "Bearer mine"}}},
		"relative path":    {Connection: conn, Method: "GET", Path: "api/users"},
		"unknown encoding": {Connection: conn, Method: "GET", Path: "/api/users", ResponseEncoding: "hex"},
		"other host":       {Connection: conn, Method: "GET", Path: "//evil.example.com/x"},
	} {
		require.Equal(
			t,
			http.StatusBadRequest,
			xrpc.Procedure(ts.Handler(credential.Proxy), in, &out),
			name,
		)
	}
	require.Empty(t, src.lastAuth)
}

func TestCredentialProxyRefusesAccountSessions(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, admin)
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var out struct{ Error string }
	require.Equal(t, http.StatusUnauthorized, xrpc.Procedure(
		ts.Handler(credential.Proxy),
		habitat.NetworkHabitatCredentialProxyInput{
			Connection: "c",
			Method:     "GET",
			Path:       "/",
		},
		&out,
	))
}

// An installed app gets one answer for a connection it may not use, whatever
// it asks of it, and for one that does not exist, so it can neither confirm
// an ID nor find the connection's hosts by trying them.
func TestInstallationCannotProbeConnections(t *testing.T) {
	e := setup(t)
	groups, creds := e.ts.Services.Groups, e.ts.Services.Credentials
	group := syntax.DID(e.org)
	const missing = "missing"
	shared := string(connectChat(t, e.ts, e.org, bob, "bob-key", true).ID)
	answer := func(h http.HandlerFunc, in any) (int, string) {
		t.Helper()
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
		return w.Code, w.Body.String()
	}
	requireOneAnswer := func(want int, code string, connections ...string) {
		t.Helper()
		_, first := answer(e.ts.Handler(credential.VerifyWebhook),
			habitat.NetworkHabitatCredentialVerifyWebhookInput{Connection: missing})
		for _, connection := range connections {
			status, body := answer(e.ts.Handler(credential.VerifyWebhook),
				habitat.NetworkHabitatCredentialVerifyWebhookInput{Connection: connection})
			require.Equal(t, want, status, connection)
			require.Equal(t, first, body, connection)
			for _, asked := range []string{"", host, "wrong.example.com"} {
				status, body := answer(e.ts.Handler(credential.Proxy),
					habitat.NetworkHabitatCredentialProxyInput{
						Connection: connection, Method: "GET", Path: "/", Host: asked,
					})
				require.Equal(t, want, status, "%s at %q", connection, asked)
				require.Equal(t, first, body, "%s at %q", connection, asked)
				require.Contains(t, body, code)
			}
		}
	}

	for name, slice := range map[string]string{
		"another connection": useScope + "&connection=elsewhere",
		"another provider":   "credential:slack.com?action=proxy",
	} {
		installed, err := groups.Install(t.Context(), atgrp.InstallInput{
			Group: group, ClientID: app, Scopes: []string{slice},
			ApprovedBy: admin, ApprovedAt: time.Now(),
		})
		require.NoError(t, err, name)
		e.session.Caller = authn.Installation{
			Group: group, ID: installed.ID, ClientID: app,
			Scopes: scope.Granted([]string{useScope, slice}, group),
		}
		requireOneAnswer(
			http.StatusBadRequest, "ConnectionUnavailable", missing, e.conn, shared)
	}
	// Each try is on record, one with the wrong host too.
	events, err := creds.ListEvents(
		t.Context(), group, credentials.ConnectionID(e.conn), 100, time.Time{})
	require.NoError(t, err)
	denied := 0
	for _, event := range events {
		if event.Consumer == credentials.ConsumerID(app) && event.Outcome == "denied" {
			denied++
		}
	}
	require.Equal(t, 8, denied)

	require.NoError(t, groups.SetInstallationPaused(t.Context(), group, app, true))
	requireOneAnswer(http.StatusForbidden, "NotAuthorized", missing, e.conn, shared)
	require.Empty(t, e.src.lastAuth)
}

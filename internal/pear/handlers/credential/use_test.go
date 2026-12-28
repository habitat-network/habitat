package credential_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/pear/handlers"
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

// Whoever may use no connection gets one answer, whether there is one or not.
func TestCredentialUseDoesNotTellWhatExists(t *testing.T) {
	e := setup(t)
	ask := func(connection string) []string {
		var said []string
		for _, call := range []struct {
			do http.HandlerFunc
			in any
		}{
			{e.ts.Handler(credential.Proxy), habitat.NetworkHabitatCredentialProxyInput{
				Connection: connection, Method: "GET", Path: "/api/users",
			}},
			// The connection's hosts are not told either.
			{e.ts.Handler(credential.Proxy), habitat.NetworkHabitatCredentialProxyInput{
				Connection: connection, Method: "GET", Path: "/", Host: "other.example",
			}},
			{e.ts.Handler(credential.VerifyWebhook), habitat.NetworkHabitatCredentialVerifyWebhookInput{
				Connection: connection, Body: "{}",
			}},
		} {
			var out struct{ Error, Message string }
			status := httpx_testutil.NewTestXRPCClient(t).Procedure(call.do, call.in, &out)
			said = append(said, fmt.Sprint(status, " ", out.Error, " ", out.Message))
		}
		return said
	}
	for name, as := range map[string]func(){
		"no scope": func() { e.as(admin, app) },
		"no role":  func() { e.as(bob, app, useScope) },
		"another connection's scope": func() {
			e.as(admin, app, useScope+"&connection=other")
		},
	} {
		t.Run(name, func(t *testing.T) {
			as()
			require.Equal(t, ask("missing"), ask(e.conn))
		})
	}
	// Who may use it is told when it is gone, and which hosts it has.
	e.as(admin, app, useScope)
	require.Contains(t, ask("missing")[0], "ConnectionUnavailable")
	require.Contains(t, ask(e.conn)[1], "InvalidRequest")
}

// unread fails the test when a handler reads it.
type unread struct{ t *testing.T }

func (u unread) Read([]byte) (int, error) {
	u.t.Error("the body was read")
	return 0, io.EOF
}

func TestCredentialUseReadsNoBodyBeforeItKnowsTheCaller(t *testing.T) {
	e := setup(t)
	e.session.Caller = authn.Service{DID: admin}
	for _, handler := range []handlers.Func{credential.Proxy, credential.VerifyWebhook} {
		res := httpx_testutil.NewTestXRPCClient(t).Do(
			e.ts.Handler(handler), httptest.NewRequest(http.MethodPost, "/", unread{t}))
		require.Equal(t, http.StatusUnauthorized, res.Code)
	}
}

func TestCredentialUseLimitsBodies(t *testing.T) {
	e := setup(t)
	xrpc := httpx_testutil.NewTestXRPCClient(t)
	var out struct{ Error string }
	proxy := func(size int) int {
		return xrpc.Procedure(
			e.ts.Handler(credential.Proxy),
			habitat.NetworkHabitatCredentialProxyInput{
				Connection: e.conn,
				Method:     "POST",
				Path:       "/api/users",
				Body:       strings.Repeat("a", size),
			},
			&out,
		)
	}
	require.Equal(t, http.StatusOK, proxy(4<<20))
	require.Equal(t, http.StatusRequestEntityTooLarge, proxy(5<<20))
	require.Equal(t, "PayloadTooLarge", out.Error)

	// GitHub sends payloads of up to 25 MB, whose quotes are escaped here.
	const largest = 25 << 20
	status, valid := e.verify(t, strings.Repeat(`"`, largest))
	require.Equal(t, http.StatusOK, status)
	require.False(t, valid)
	for _, body := range []string{
		strings.Repeat("a", largest+1), strings.Repeat(`"`, largest+1<<20),
	} {
		status, _ = e.verify(t, body)
		require.Equal(t, http.StatusRequestEntityTooLarge, status)
	}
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

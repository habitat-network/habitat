package oauthserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/usersession"
)

func TestValidReturnTo(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"/ui/memory/share?id=abc", true},
		{"/ui/", true},
		{"/ui/a/b?x=1", true},
		{"/ui/x/", true},
		{"/ui/x#frag", false},
		{"/ui/x#/../../oauth", false},
		{"/ui/x#/../../oauth/authorize?client_id=https://evil.example/c&request_uri=x", false},
		{"/ui/x#/../../ui-api/session", false},
		{"/ui//evil.example", false},
		{"/ui/./x", false},
		{"/ui/x/..", false},
		{"/ui/%2e/x", false},
		{"", false},
		{"/", false},
		{"/uix", false},
		{"/ui", false},
		{"//evil.example", false},
		{"//evil.example/ui/", false},
		{"https://evil.example/ui/", false},
		{"/ui/../oauth/authorize", false},
		{`/ui\evil`, false},
		{`\/evil.example`, false},
		{"/ui/%2e%2e/oauth", false},
		{"/ui/%2E%2E/oauth", false},
		{"/ui/./../oauth", false},
		{"/ui/\t/x", false},
		{"/ui/\n/x", false},
		{"https:/ui/x", false},
	} {
		t.Run(tc.in, func(t *testing.T) {
			require.Equal(t, tc.want, validReturnTo(tc.in))
		})
	}
}

// whoAmI GETs the session endpoint with client's cookies and returns the
// status, headers and decoded body (nil when it is not a JSON object).
func whoAmI(t *testing.T, client *http.Client, base string) (int, http.Header, map[string]string) {
	t.Helper()
	resp, err := client.Get(base + UserSessionPath)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, resp.Header, body
}

func TestUserSessionEndpoint(t *testing.T) {
	_, server, client, _ := newSessionTestServer(t)

	status, header, _ := whoAmI(t, client, server.URL)
	require.Equal(t, http.StatusUnauthorized, status)
	require.Equal(t, "no-store", header.Get("Cache-Control"))

	signIn(t, client, server.URL, "did:plc:alice")

	status, header, body := whoAmI(t, client, server.URL)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "no-store", header.Get("Cache-Control"))
	// The dummy directory gives every DID this handle.
	require.Equal(t, map[string]string{
		"did":    "did:plc:alice",
		"handle": "example.handle.com",
	}, body)
}

func TestUserSessionCookieGone(t *testing.T) {
	oauthServer, server, client, _ := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	cookie := jarSession(t, client, server.URL)
	require.NotNil(t, cookie)
	// Delete the record behind the cookie, leaving the cookie.
	r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	r.AddCookie(cookie)
	require.NoError(t, oauthServer.userSessions.End(t.Context(), httptest.NewRecorder(), r))
	require.NotNil(t, jarSession(t, client, server.URL))

	status, header, _ := whoAmI(t, client, server.URL)

	require.Equal(t, http.StatusUnauthorized, status)
	var expired bool
	for _, c := range (&http.Response{Header: header}).Cookies() {
		if c.Name == usersession.CookieName {
			expired = c.MaxAge < 0
		}
	}
	require.True(t, expired, "should expire the dead cookie")
	require.Nil(t, jarSession(t, client, server.URL))
}

func TestUserSessionRejectsCrossOrigin(t *testing.T) {
	_, server, client, _ := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")

	req, err := http.NewRequest(http.MethodGet, server.URL+UserSessionPath, http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

// postSignIn POSTs body as JSON to the sign-in endpoint, with origin as its
// Origin header when not empty, and returns the status and decoded body.
func postSignIn(
	t *testing.T,
	client *http.Client,
	base string,
	origin string,
	body any,
) (int, map[string]string) {
	t.Helper()
	b, err := json.Marshal(body)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, base+UserSessionSignInPath, bytes.NewReader(b))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var out map[string]string
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	return resp.StatusCode, out
}

type signInBody struct {
	Handle   string `json:"handle"`
	ReturnTo string `json:"return_to"`
}

func TestSignInWithExistingSessionReturnsReturnTo(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	calls := pds.AuthorizeCalls.Load()

	status, body := postSignIn(t, client, server.URL, "", signInBody{"did:plc:alice", "/ui/x"})

	require.Equal(t, http.StatusOK, status)
	require.Equal(t, map[string]string{"redirect": "/ui/x"}, body)
	require.Equal(t, calls, pds.AuthorizeCalls.Load(), "the provider should not be asked")
}

func TestSignInWithOtherAccountsSessionRunsProvider(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	calls := pds.AuthorizeCalls.Load()

	status, body := postSignIn(t, client, server.URL, "", signInBody{"did:plc:bob", "/ui/x"})

	require.Equal(t, http.StatusOK, status)
	require.True(t, strings.HasPrefix(body["redirect"], pds.Server.URL), body["redirect"])
	require.Equal(t, calls+1, pds.AuthorizeCalls.Load())
	s, ok := readSession(t, oauthServer, jarSession(t, client, server.URL).Value)
	require.True(t, ok, "asking to sign in as bob leaves alice's session alone")
	require.Equal(t, syntax.DID("did:plc:alice"), s.DID)
}

func TestSignInRunsProviderThenReturns(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)

	status, body := postSignIn(t, client, server.URL, "", signInBody{"did:plc:alice", "/ui/x"})
	require.Equal(t, http.StatusOK, status)
	redirect := body["redirect"]
	require.True(t, strings.HasPrefix(redirect, pds.Server.URL), redirect)
	require.Equal(t, int64(1), pds.AuthorizeCalls.Load())

	// Follow the provider back through /oauth-callback.
	var loc *url.URL
	next := redirect
	for range 5 {
		resp, err := client.Get(next)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusSeeOther, resp.StatusCode)
		loc, err = resp.Location()
		require.NoError(t, err)
		require.Empty(t, loc.Query().Get("code"), "no authorization code is ever minted")
		if loc.Path == "/ui/x" {
			break
		}
		next = loc.String()
	}
	require.Equal(t, server.URL+"/ui/x", loc.String())

	cookie := jarSession(t, client, server.URL)
	require.NotNil(t, cookie, "sign-in should start a session")
	s, ok := readSession(t, oauthServer, cookie.Value)
	require.True(t, ok)
	require.Equal(t, syntax.DID("did:plc:alice"), s.DID)
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	var hint bool
	for _, c := range client.Jar.Cookies(u) {
		hint = hint || c.Name == LoginHintCookieName
	}
	require.True(t, hint, "sign-in should remember the login")
}

func TestSignInRejectsBadReturnTo(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)

	status, body := postSignIn(
		t, client, server.URL, "", signInBody{"did:plc:alice", "//evil.example"},
	)

	require.Equal(t, http.StatusBadRequest, status)
	require.NotEmpty(t, body["message"])
	require.Zero(t, pds.AuthorizeCalls.Load())
}

func TestSignInRejectsGroupAccount(t *testing.T) {
	groups, _, orgDID := newTestGroup(t, "did:web:example.did.com")
	_, server, client, pds := newSessionTestServerWithGroups(t, groups)

	status, body := postSignIn(t, client, server.URL, "", signInBody{orgDID.String(), "/ui/x"})

	require.Equal(t, http.StatusBadRequest, status)
	require.NotEmpty(t, body["message"])
	require.Zero(t, pds.AuthorizeCalls.Load())
}

func TestSignInRejectsEmptyHandle(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)

	status, body := postSignIn(t, client, server.URL, "", signInBody{"  ", "/ui/x"})

	require.Equal(t, http.StatusBadRequest, status)
	require.NotEmpty(t, body["message"])
	require.Zero(t, pds.AuthorizeCalls.Load())
}

func TestSignInRejectsCrossOrigin(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)

	status, _ := postSignIn(
		t, client, server.URL, "https://evil.example", signInBody{"did:plc:alice", "/ui/x"},
	)

	require.Equal(t, http.StatusForbidden, status)
	require.Zero(t, pds.AuthorizeCalls.Load())
}

func TestSignInAcceptsIssuerOrigin(t *testing.T) {
	_, server, client, _ := newSessionTestServer(t)

	status, _ := postSignIn(
		t, client, server.URL, "https://habitat.example", signInBody{"did:plc:alice", "/ui/x"},
	)

	require.Equal(t, http.StatusOK, status)
}

func TestSignInRequiresJSON(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)

	resp, err := client.PostForm(
		server.URL+UserSessionSignInPath,
		url.Values{"handle": {"did:plc:alice"}, "return_to": {"/ui/x"}},
	)
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode)
	require.Zero(t, pds.AuthorizeCalls.Load())
}

// TestCallbackRefusesBadReturnTo: a hop whose return_to is not acceptable is
// refused before the provider exchange, and starts no session.
func TestCallbackRefusesBadReturnTo(t *testing.T) {
	oauthServer, server, client, _ := newSessionTestServer(t)
	r := httptest.NewRequest(http.MethodGet, server.URL, http.NoBody)
	cookie, err := oauthServer.sessionStore.Get(r, sessionName)
	require.NoError(t, err)
	require.NoError(t, saveLoginHop(cookie, "hop-state", loginHop{
		Subject: "did:plc:alice", ReturnTo: "//evil.example",
	}))
	rec := httptest.NewRecorder()
	require.NoError(t, cookie.Save(r, rec))
	setJarCookies(t, client, server.URL, rec)

	resp, err := client.Get(server.URL + "/oauth-callback?state=hop-state")
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Empty(t, resp.Header.Get("Location"))
	require.Nil(t, jarSession(t, client, server.URL))
}

// TestCallbackRefusesGroupSubject: a sign-in hop for a group starts no
// session, even once the provider exchange succeeds.
func TestCallbackRefusesGroupSubject(t *testing.T) {
	groups, _, orgDID := newTestGroup(t, "did:web:example.did.com")
	oauthServer, server, client, _ := newSessionTestServerWithGroups(t, groups)
	r := httptest.NewRequest(http.MethodGet, server.URL, http.NoBody)
	cookie, err := oauthServer.sessionStore.Get(r, sessionName)
	require.NoError(t, err)
	require.NoError(t, saveLoginHop(cookie, "hop-state", loginHop{
		Subject: orgDID, ReturnTo: "/ui/x",
	}))
	rec := httptest.NewRecorder()
	require.NoError(t, cookie.Save(r, rec))
	setJarCookies(t, client, server.URL, rec)

	resp, err := client.Get(server.URL + "/oauth-callback?state=hop-state")
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Empty(t, resp.Header.Get("Location"))
	require.Nil(t, jarSession(t, client, server.URL))
	for _, c := range resp.Cookies() {
		require.NotEqual(t, LoginHintCookieName, c.Name, "no login hint for a group")
	}
}

// TestCallbackReturnToLocationIsVerbatim: the 303 carries return_to exactly
// as validated, query included.
func TestCallbackReturnToLocationIsVerbatim(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)
	status, body := postSignIn(
		t, client, server.URL, "", signInBody{"did:plc:alice", "/ui/a/b?x=1&y=%2F"},
	)
	require.Equal(t, http.StatusOK, status)
	require.True(t, strings.HasPrefix(body["redirect"], pds.Server.URL))

	resp, err := client.Get(body["redirect"])
	require.NoError(t, err)
	_ = resp.Body.Close()
	resp, err = client.Get(resp.Header.Get("Location"))
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	require.Equal(t, "/ui/a/b?x=1&y=%2F", resp.Header.Get("Location"))
}

// TestSignInCallbackSessionStartErrorFails: for pear's own sign-in the
// session is the whole outcome, so a session that can't start is an error.
func TestSignInCallbackSessionStartErrorFails(t *testing.T) {
	oauthServer, server, client, _ := newSessionTestServer(t)
	oauthServer.userSessions = failingStart{UserSessions: oauthServer.userSessions}

	status, body := postSignIn(t, client, server.URL, "", signInBody{"did:plc:alice", "/ui/x"})
	require.Equal(t, http.StatusOK, status)

	next := body["redirect"]
	for range 5 {
		resp, err := client.Get(next)
		require.NoError(t, err)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			require.Equal(t, http.StatusInternalServerError, resp.StatusCode)
			return
		}
		loc, err := resp.Location()
		require.NoError(t, err)
		require.NotEqual(t, "/ui/x", loc.Path, "sign-in should not finish without a session")
		next = loc.String()
	}
	t.Fatal("too many redirects")
}

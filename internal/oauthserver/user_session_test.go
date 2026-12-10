package oauthserver

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"golang.org/x/oauth2"

	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/usersession"
)

// sessionTestRedirectURI is where signIn's localhost client gets its code.
const sessionTestRedirectURI = "http://127.0.0.1/callback"

// newSessionTestServer returns an OAuthServer over a passthrough PDS provider,
// an httptest TLS server routing /authorize, /oauth-callback, /forget,
// /opensocial and the MCP and /ui-api paths to it, and a cookie-jar client
// that does not follow redirects.
func newSessionTestServer(
	t *testing.T,
) (*OAuthServer, *httptest.Server, *http.Client, *login_testutil.PassthroughProvider) {
	t.Helper()
	return newSessionTestServerWithGroups(t, nil)
}

// newSessionTestServerWithGroups is newSessionTestServer serving groups
// (nil for none). Routes for later handlers are added to its mux.
func newSessionTestServerWithGroups(
	t *testing.T,
	groups Groups,
) (*OAuthServer, *httptest.Server, *http.Client, *login_testutil.PassthroughProvider) {
	t.Helper()
	secretStr, err := encrypt.GenerateKey()
	require.NoError(t, err)
	secret, err := encrypt.ParseKey(secretStr)
	require.NoError(t, err)

	pds := login_testutil.NewPassthroughProvider(t)
	oauthServer, err := NewOAuthServer(
		secret,
		&login.Router{Pds: pds},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		groups,
		nil,
		nil,
		"",
		usersession.New(keyval_testutil.New(t)),
	)
	require.NoError(t, err)

	mux := http.NewServeMux()
	mux.HandleFunc("/authorize", oauthServer.HandleAuthorize)
	mux.HandleFunc("/oauth-callback", oauthServer.HandleCallback)
	mux.HandleFunc("POST /forget", oauthServer.HandleForgetLogin)
	mux.HandleFunc("/oauth/opensocial", oauthServer.HandleOpensocial)
	mux.HandleFunc("/oauth/consent", oauthServer.HandleConsent)
	mux.HandleFunc("POST "+MCPRegisterPath, oauthServer.HandleMCPRegister)
	mux.HandleFunc("GET "+MCPAuthorizePath, oauthServer.HandleMCPAuthorize)
	mux.HandleFunc(MCPAuthorizeSubmitPath, oauthServer.HandleMCPAuthorizeSubmit)
	mux.HandleFunc("GET "+UserSessionPath, oauthServer.HandleUserSession)
	mux.HandleFunc("POST "+UserSessionSignInPath, oauthServer.HandleUserSessionSignIn)
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	pds.RedirectURI = server.URL + "/oauth-callback"

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return oauthServer, server, client, pds
}

// sessionTestAuthorizeURL is an authorize request from a localhost client
// asking for no scopes, so a completed sign-in redirects straight back to it.
func sessionTestAuthorizeURL(base string, loginHint string) string {
	return sessionTestAuthorizeURLWith(base, loginHint, nil)
}

// sessionTestAuthorizeURLWith is sessionTestAuthorizeURL with extra query
// parameters (e.g. scope, prompt) set on it.
func sessionTestAuthorizeURLWith(base string, loginHint string, extra url.Values) string {
	clientID := "http://localhost/?redirect_uri=" + url.QueryEscape(sessionTestRedirectURI)
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {sessionTestRedirectURI},
		"state":                 {"test-state"},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(oauth2.GenerateVerifier())},
		"code_challenge_method": {"S256"},
		"login_hint":            {loginHint},
	}
	maps.Copy(q, extra)
	return base + "/authorize?" + q.Encode()
}

// signIn drives /authorize?login_hint=<handle> through the provider callback
// to completion and returns where the final redirect sends the browser.
func signIn(t *testing.T, client *http.Client, base string, handle string) *url.URL {
	t.Helper()
	resp, err := client.Get(sessionTestAuthorizeURL(base, handle))
	require.NoError(t, err)
	return followToClient(t, client, resp)
}

// followToClient follows resp's redirects, closing each body, until one
// leaves for the client's redirect URI, and returns that redirect's target.
func followToClient(t *testing.T, client *http.Client, resp *http.Response) *url.URL {
	t.Helper()
	for range 10 {
		_ = resp.Body.Close()
		require.Equal(t, http.StatusSeeOther, resp.StatusCode, "sign-in stopped early")
		loc, err := resp.Location()
		require.NoError(t, err)
		if strings.HasPrefix(loc.String(), sessionTestRedirectURI) {
			require.NotEmpty(t, loc.Query().Get("code"), "sign-in should finish with a code")
			return loc
		}
		resp, err = client.Get(loc.String())
		require.NoError(t, err)
	}
	t.Fatal("too many redirects")
	return nil
}

// jarSession returns the habitat_session cookie client holds for base.
func jarSession(t *testing.T, client *http.Client, base string) *http.Cookie {
	t.Helper()
	u, err := url.Parse(base)
	require.NoError(t, err)
	for _, c := range client.Jar.Cookies(u) {
		if c.Name == usersession.CookieName {
			return c
		}
	}
	return nil
}

// readSession reads the session a browser sending cookie value would have.
func readSession(t *testing.T, o *OAuthServer, value string) (usersession.Session, bool) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	r.AddCookie(&http.Cookie{Name: usersession.CookieName, Value: value})
	s, ok, err := o.userSessions.Read(t.Context(), httptest.NewRecorder(), r)
	require.NoError(t, err)
	return s, ok
}

func TestCallbackStartsSession(t *testing.T) {
	oauthServer, server, client, _ := newSessionTestServer(t)

	signIn(t, client, server.URL, "did:plc:alice")

	cookie := jarSession(t, client, server.URL)
	require.NotNil(t, cookie, "sign-in should start a session")
	s, ok := readSession(t, oauthServer, cookie.Value)
	require.True(t, ok)
	require.Equal(t, syntax.DID("did:plc:alice"), s.DID)
}

func TestForgetLoginEndsSession(t *testing.T) {
	oauthServer, server, client, _ := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	cookie := jarSession(t, client, server.URL)
	require.NotNil(t, cookie)

	resp, err := client.Post(server.URL+"/forget", "", http.NoBody)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	_, ok := readSession(t, oauthServer, cookie.Value)
	require.False(t, ok, "forget-login should end the session")
	expired := map[string]bool{}
	for _, c := range resp.Cookies() {
		expired[c.Name] = c.MaxAge < 0
	}
	require.True(t, expired[usersession.CookieName], "should expire the session cookie")
	require.True(t, expired[LoginHintCookieName], "should still expire the login hint")
	require.Nil(t, jarSession(t, client, server.URL))
}

func TestNewLoginReplacesSession(t *testing.T) {
	oauthServer, server, client, _ := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	alice := jarSession(t, client, server.URL)
	require.NotNil(t, alice)

	signIn(t, client, server.URL, "did:plc:bob")

	_, ok := readSession(t, oauthServer, alice.Value)
	require.False(t, ok, "signing in again should end the previous session")
	bob := jarSession(t, client, server.URL)
	require.NotNil(t, bob)
	s, ok := readSession(t, oauthServer, bob.Value)
	require.True(t, ok)
	require.Equal(t, syntax.DID("did:plc:bob"), s.DID)
}

// TestOrgSignInStartsSessionForMember signs in as an org through its member:
// the session belongs to the member, never the org.
func TestOrgSignInStartsSessionForMember(t *testing.T) {
	memberDID := syntax.DID(
		"did:web:example.did.com",
	) // the dummy directory resolves any handle to this
	groups, _, orgDID := newTestGroup(t, memberDID)
	oauthServer, server, client, _ := newSessionTestServerWithGroups(t, groups)

	resp, err := client.Get(sessionTestAuthorizeURL(server.URL, orgDID.String()))
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	require.Equal(t, opensocialPath, resp.Header.Get("Location"))

	resp, err = client.PostForm(
		server.URL+"/oauth/opensocial",
		url.Values{"handle": {"admin.example.com"}},
	)
	require.NoError(t, err)
	followToClient(t, client, resp)

	cookie := jarSession(t, client, server.URL)
	require.NotNil(t, cookie, "org sign-in should start a session")
	s, ok := readSession(t, oauthServer, cookie.Value)
	require.True(t, ok)
	require.Equal(t, memberDID, s.DID)
	require.NotEqual(t, orgDID, s.DID)
}

// withScopes asks for a scope, so the client has something to consent to.
var withScopes = url.Values{"scope": {"atproto"}}

// authorizeHop GETs an authorize URL and returns where its 303 sends the
// browser, without following it.
func authorizeHop(t *testing.T, client *http.Client, authorizeURL string) string {
	t.Helper()
	resp, err := client.Get(authorizeURL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	return resp.Header.Get("Location")
}

// forgetRememberedLogin drops the login-hint cookie from client's jar,
// leaving its session.
func forgetRememberedLogin(t *testing.T, client *http.Client, base string) {
	t.Helper()
	u, err := url.Parse(base)
	require.NoError(t, err)
	client.Jar.SetCookies(u, []*http.Cookie{{Name: LoginHintCookieName, Path: "/", MaxAge: -1}})
}

// setJarCookies stores the cookies rec set as if base had set them.
func setJarCookies(t *testing.T, client *http.Client, base string, rec *httptest.ResponseRecorder) {
	t.Helper()
	u, err := url.Parse(base)
	require.NoError(t, err)
	client.Jar.SetCookies(u, rec.Result().Cookies())
}

// pendingSubject returns the subject of the authorization request client's
// cookie points at.
func pendingSubject(t *testing.T, o *OAuthServer, client *http.Client, base string) string {
	t.Helper()
	u, err := url.Parse(base)
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodGet, base, http.NoBody)
	for _, c := range client.Jar.Cookies(u) {
		r.AddCookie(c)
	}
	cookie, err := o.sessionStore.Get(r, sessionName)
	require.NoError(t, err)
	requestKey := pendingRequestKey(cookie)
	require.NotEmpty(t, requestKey)
	requester, err := o.storage.GetPARSession(t.Context(), requestKey)
	require.NoError(t, err)
	return requester.GetSession().GetSubject()
}

func TestAuthorizeSkipsProviderWithSession(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	calls := pds.AuthorizeCalls.Load()

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, "did:plc:alice", withScopes),
	)

	require.Equal(t, consentPath, loc)
	require.Equal(t, calls, pds.AuthorizeCalls.Load(), "the provider should not be asked again")
	resp, err := client.Get(server.URL + "/oauth/consent")
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "the session should count as the sign-in")
}

func TestAuthorizeWithSessionAndNoHintUsesSession(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	forgetRememberedLogin(t, client, server.URL)
	calls := pds.AuthorizeCalls.Load()

	loc := authorizeHop(t, client, sessionTestAuthorizeURLWith(server.URL, "", withScopes))

	require.Equal(t, consentPath, loc)
	require.Equal(t, calls, pds.AuthorizeCalls.Load())
	require.Equal(t, "did:plc:alice", pendingSubject(t, oauthServer, client, server.URL))
}

// TestAuthorizeSessionOutranksRememberedLogin: with no login hint, the
// session's account wins over the remembered one.
func TestAuthorizeSessionOutranksRememberedLogin(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	rec := httptest.NewRecorder()
	oauthServer.loginHint.set(t.Context(), rec, nil, "did:plc:bob")
	setJarCookies(t, client, server.URL, rec)
	calls := pds.AuthorizeCalls.Load()

	loc := authorizeHop(t, client, sessionTestAuthorizeURLWith(server.URL, "", withScopes))

	require.Equal(t, consentPath, loc)
	require.Equal(t, calls, pds.AuthorizeCalls.Load())
	require.Equal(t, "did:plc:alice", pendingSubject(t, oauthServer, client, server.URL))
}

// TestAuthorizeNoScopesWithSessionShowsConsent: a request for no scopes
// signed in by the session alone still asks the user, so no site learns who
// is visiting without them knowing.
func TestAuthorizeNoScopesWithSessionShowsConsent(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	calls := pds.AuthorizeCalls.Load()

	loc := authorizeHop(t, client, sessionTestAuthorizeURL(server.URL, "did:plc:alice"))

	require.Equal(t, consentPath, loc)
	require.Equal(t, calls, pds.AuthorizeCalls.Load())
	resp, err := client.Post(server.URL+"/oauth/consent", "", http.NoBody)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	u, err := resp.Location()
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(u.String(), sessionTestRedirectURI), "got %s", u)
	require.NotEmpty(t, u.Query().Get("code"))
}

// TestAuthorizeNoScopesFinishesAfterProviderLogin: a request for no scopes
// whose user just signed in with their provider finishes at once.
func TestAuthorizeNoScopesFinishesAfterProviderLogin(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)

	loc := authorizeHop(t, client, sessionTestAuthorizeURL(server.URL, "did:plc:alice"))
	require.True(t, strings.HasPrefix(loc, pds.Server.URL), "got %s", loc)
	loc = authorizeHop(t, client, loc) // the provider sends the browser back
	loc = authorizeHop(t, client, loc) // the callback

	require.True(t, strings.HasPrefix(loc, sessionTestRedirectURI), "got %s", loc)
	u, err := url.Parse(loc)
	require.NoError(t, err)
	require.NotEmpty(t, u.Query().Get("code"))
}

func TestAuthorizeDifferentHintIgnoresSession(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	alice := jarSession(t, client, server.URL)
	require.NotNil(t, alice)
	calls := pds.AuthorizeCalls.Load()

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, "did:plc:bob", withScopes),
	)

	require.True(
		t,
		strings.HasPrefix(loc, pds.Server.URL),
		"should go to the provider, got %s",
		loc,
	)
	require.Equal(t, calls+1, pds.AuthorizeCalls.Load())
	_, ok := readSession(t, oauthServer, alice.Value)
	require.True(t, ok, "asking for another account leaves the session alone")
}

func TestAuthorizePromptLoginIgnoresSession(t *testing.T) {
	for _, prompt := range []string{"login", "select_account"} {
		t.Run(prompt, func(t *testing.T) {
			_, server, client, pds := newSessionTestServer(t)
			signIn(t, client, server.URL, "did:plc:alice")
			extra := url.Values{"scope": {"atproto"}, "prompt": {prompt}}

			loc := authorizeHop(
				t,
				client,
				sessionTestAuthorizeURLWith(server.URL, "did:plc:alice", extra),
			)
			require.True(
				t,
				strings.HasPrefix(loc, pds.Server.URL),
				"should go to the provider, got %s",
				loc,
			)

			loc = authorizeHop(t, client, sessionTestAuthorizeURLWith(server.URL, "", extra))
			require.Equal(t, disambiguationPath, loc)
		})
	}
}

// TestAuthorizeSessionWithoutCredentialsFallsBack: a session whose account
// the provider no longer holds credentials for is ended, not used.
func TestAuthorizeSessionWithoutCredentialsFallsBack(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	alice := jarSession(t, client, server.URL)
	require.NotNil(t, alice)
	pds.SignedOut = map[string]bool{"did:plc:alice": true}

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, "did:plc:alice", withScopes),
	)

	require.True(
		t,
		strings.HasPrefix(loc, pds.Server.URL),
		"should go to the provider, got %s",
		loc,
	)
	_, ok := readSession(t, oauthServer, alice.Value)
	require.False(t, ok, "the session should be ended")
	require.Nil(t, jarSession(t, client, server.URL), "the session cookie should be expired")
}

func TestAuthorizeEndedSessionTakesProvider(t *testing.T) {
	_, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	resp, err := client.Post(server.URL+"/forget", "", http.NoBody)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, "did:plc:alice", withScopes),
	)
	require.True(
		t,
		strings.HasPrefix(loc, pds.Server.URL),
		"should go to the provider, got %s",
		loc,
	)

	loc = authorizeHop(t, client, sessionTestAuthorizeURLWith(server.URL, "", withScopes))
	require.Equal(t, disambiguationPath, loc)
}

// TestAuthorizeGroupSessionTakesOpensocial: a session is never for a group,
// but if one were, the group's own sign-in still runs.
func TestAuthorizeGroupSessionTakesOpensocial(t *testing.T) {
	groups, _, orgDID := newTestGroup(t, "did:web:example.did.com")
	oauthServer, server, client, pds := newSessionTestServerWithGroups(t, groups)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, server.URL, http.NoBody)
	require.NoError(t, oauthServer.userSessions.Start(t.Context(), rec, r, orgDID))
	setJarCookies(t, client, server.URL, rec)

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, orgDID.String(), withScopes),
	)

	require.Equal(t, opensocialPath, loc)
	require.Zero(t, pds.AuthorizeCalls.Load())
}

// failingSessions is a UserSessions whose Read fails.
type failingSessions struct {
	UserSessions
}

func (failingSessions) Read(
	context.Context, http.ResponseWriter, *http.Request,
) (usersession.Session, bool, error) {
	return usersession.Session{}, false, errors.New("store down")
}

// TestAuthorizeSessionReadErrorTakesProvider: a session that can't be read
// fails open to the provider login.
func TestAuthorizeSessionReadErrorTakesProvider(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	oauthServer.userSessions = failingSessions{UserSessions: oauthServer.userSessions}

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, "did:plc:alice", withScopes),
	)

	require.True(
		t,
		strings.HasPrefix(loc, pds.Server.URL),
		"should go to the provider, got %s",
		loc,
	)
}

// TestAuthorizeSignInCheckErrorTakesProvider: when the provider can't say
// whether the session's account is still signed in, the request takes the
// provider login and the session is kept.
func TestAuthorizeSignInCheckErrorTakesProvider(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	alice := jarSession(t, client, server.URL)
	require.NotNil(t, alice)
	pds.SignedInErr = errors.New("no email provisioned")

	for _, hint := range []string{"did:plc:alice", "did:plc:bob"} {
		loc := authorizeHop(t, client, sessionTestAuthorizeURLWith(server.URL, hint, withScopes))
		require.True(
			t,
			strings.HasPrefix(loc, pds.Server.URL),
			"%s should go to the provider, got %s",
			hint,
			loc,
		)
	}
	_, ok := readSession(t, oauthServer, alice.Value)
	require.True(t, ok, "the session should be kept")
}

// TestAuthorizeOtherHintKeepsSignedOutSession: a request for another account
// never checks or ends the session's account.
func TestAuthorizeOtherHintKeepsSignedOutSession(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	alice := jarSession(t, client, server.URL)
	require.NotNil(t, alice)
	pds.SignedOut = map[string]bool{"did:plc:alice": true}

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, "did:plc:bob", withScopes),
	)

	require.True(
		t,
		strings.HasPrefix(loc, pds.Server.URL),
		"should go to the provider, got %s",
		loc,
	)
	_, ok := readSession(t, oauthServer, alice.Value)
	require.True(t, ok, "a sign-in as bob should leave alice's session alone")
}

// onlyMembers is Groups with membership limited to members.
type onlyMembers struct {
	Groups
	members []syntax.DID
}

func (g onlyMembers) IsMember(_ context.Context, _, actor syntax.DID) (bool, error) {
	return slices.Contains(g.members, actor), nil
}

// orgSignInTest is a server with an org whose only members are members, and a
// client holding alice's session and an org sign-in request for scopes,
// waiting at the opensocial page.
func orgSignInTest(
	t *testing.T,
	members ...syntax.DID,
) (*OAuthServer, *httptest.Server, *http.Client, *login_testutil.PassthroughProvider) {
	t.Helper()
	groups, _, orgDID := newTestGroup(t, "did:plc:alice")
	oauthServer, server, client, pds := newSessionTestServerWithGroups(
		t,
		onlyMembers{Groups: groups, members: members},
	)
	signIn(t, client, server.URL, "did:plc:alice")
	require.NotNil(t, jarSession(t, client, server.URL))
	forgetRememberedLogin(t, client, server.URL)

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, orgDID.String(), withScopes),
	)
	require.Equal(t, opensocialPath, loc)
	return oauthServer, server, client, pds
}

// postOrgSignIn submits the opensocial form as handle and returns where its
// 303 goes, or the status code when it doesn't redirect.
func postOrgSignIn(t *testing.T, client *http.Client, base, handle string) (int, string) {
	t.Helper()
	resp, err := client.PostForm(base+"/oauth/opensocial", url.Values{"handle": {handle}})
	require.NoError(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

func TestOrgSignInSkipsNestedLoginWithSession(t *testing.T) {
	_, server, client, pds := orgSignInTest(t, "did:plc:alice")
	calls := pds.AuthorizeCalls.Load()

	code, loc := postOrgSignIn(t, client, server.URL, "did:plc:alice")

	require.Equal(t, http.StatusSeeOther, code)
	require.Equal(t, consentPath, loc)
	require.Equal(t, calls, pds.AuthorizeCalls.Load(), "the provider should not be asked")
	resp, err := client.Get(server.URL + "/oauth/consent")
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(
		t,
		http.StatusOK,
		resp.StatusCode,
		"the session should count as the member's sign-in",
	)
}

// TestOrgSignInWithSessionStillChecksMembership: a session never gets a
// non-member into the org.
func TestOrgSignInWithSessionStillChecksMembership(t *testing.T) {
	_, server, client, pds := orgSignInTest(t)
	calls := pds.AuthorizeCalls.Load()

	code, loc := postOrgSignIn(t, client, server.URL, "did:plc:alice")

	require.Equal(t, http.StatusUnauthorized, code)
	require.Empty(t, loc)
	require.Equal(t, calls, pds.AuthorizeCalls.Load())
}

func TestOrgSignInOtherMemberTakesProvider(t *testing.T) {
	oauthServer, server, client, pds := orgSignInTest(t, "did:plc:alice", "did:plc:bob")
	alice := jarSession(t, client, server.URL)
	pds.SignedOut = map[string]bool{"did:plc:alice": true}
	calls := pds.AuthorizeCalls.Load()

	code, loc := postOrgSignIn(t, client, server.URL, "did:plc:bob")

	require.Equal(t, http.StatusSeeOther, code)
	require.True(
		t,
		strings.HasPrefix(loc, pds.Server.URL),
		"should go to the provider, got %s",
		loc,
	)
	require.Equal(t, calls+1, pds.AuthorizeCalls.Load())
	_, ok := readSession(t, oauthServer, alice.Value)
	require.True(t, ok, "a sign-in as bob should leave alice's session alone")
}

// TestOrgSignInPdsSignedOutKeepsSession: a member the PDS holds no
// credentials for (or can't say) signs in through the PDS, and their session,
// which may be from another provider, is kept.
func TestOrgSignInPdsSignedOutKeepsSession(t *testing.T) {
	for name, setup := range map[string]func(*login_testutil.PassthroughProvider){
		"signed out": func(pds *login_testutil.PassthroughProvider) {
			pds.SignedOut = map[string]bool{"did:plc:alice": true}
		},
		"check fails": func(pds *login_testutil.PassthroughProvider) {
			pds.SignedInErr = errors.New("no email provisioned")
		},
	} {
		t.Run(name, func(t *testing.T) {
			oauthServer, server, client, pds := orgSignInTest(t, "did:plc:alice")
			alice := jarSession(t, client, server.URL)
			setup(pds)
			calls := pds.AuthorizeCalls.Load()

			code, loc := postOrgSignIn(t, client, server.URL, "did:plc:alice")

			require.Equal(t, http.StatusSeeOther, code)
			require.True(
				t,
				strings.HasPrefix(loc, pds.Server.URL),
				"should go to the provider, got %s",
				loc,
			)
			require.Equal(t, calls+1, pds.AuthorizeCalls.Load())
			_, ok := readSession(t, oauthServer, alice.Value)
			require.True(t, ok, "the session should be kept")
		})
	}
}

// TestOrgSignInPromptIgnoresSession: prompt=login or select_account on the
// org request always takes the member's provider login.
func TestOrgSignInPromptIgnoresSession(t *testing.T) {
	for _, prompt := range []string{"login", "select_account"} {
		t.Run(prompt, func(t *testing.T) {
			groups, _, orgDID := newTestGroup(t, "did:plc:alice")
			_, server, client, pds := newSessionTestServerWithGroups(
				t,
				onlyMembers{Groups: groups, members: []syntax.DID{"did:plc:alice"}},
			)
			signIn(t, client, server.URL, "did:plc:alice")
			extra := url.Values{"scope": {"atproto"}, "prompt": {prompt}}
			require.Equal(
				t,
				opensocialPath,
				authorizeHop(
					t,
					client,
					sessionTestAuthorizeURLWith(server.URL, orgDID.String(), extra),
				),
			)
			calls := pds.AuthorizeCalls.Load()

			code, loc := postOrgSignIn(t, client, server.URL, "did:plc:alice")

			require.Equal(t, http.StatusSeeOther, code)
			require.True(
				t,
				strings.HasPrefix(loc, pds.Server.URL),
				"should go to the provider, got %s",
				loc,
			)
			require.Equal(t, calls+1, pds.AuthorizeCalls.Load())
		})
	}
}

// failingStart is a UserSessions whose Start fails.
type failingStart struct {
	UserSessions
}

func (failingStart) Start(context.Context, http.ResponseWriter, *http.Request, syntax.DID) error {
	return errors.New("store down")
}

// followToConsent follows resp's redirects until one leaves for the consent
// page, closing each body.
func followToConsent(t *testing.T, client *http.Client, resp *http.Response) {
	t.Helper()
	for range 10 {
		_ = resp.Body.Close()
		require.Equal(t, http.StatusSeeOther, resp.StatusCode, "sign-in stopped early")
		loc, err := resp.Location()
		require.NoError(t, err)
		if loc.Path == consentPath {
			return
		}
		resp, err = client.Get(loc.String())
		require.NoError(t, err)
	}
	t.Fatal("too many redirects")
}

// requireConsentReady requires that the consent page has a signed-in
// request to show.
func requireConsentReady(t *testing.T, client *http.Client, base string) {
	t.Helper()
	resp, err := client.Get(base + "/oauth/consent")
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

// TestCallbackSessionStartErrorStillSignsIn: a session that can't be started
// costs the browser its session, not the sign-in.
func TestCallbackSessionStartErrorStillSignsIn(t *testing.T) {
	t.Run("personal", func(t *testing.T) {
		oauthServer, server, client, _ := newSessionTestServer(t)
		oauthServer.userSessions = failingStart{UserSessions: oauthServer.userSessions}

		resp, err := client.Get(
			sessionTestAuthorizeURLWith(server.URL, "did:plc:alice", withScopes),
		)
		require.NoError(t, err)
		followToConsent(t, client, resp)

		requireConsentReady(t, client, server.URL)
		require.Nil(t, jarSession(t, client, server.URL))
	})
	t.Run("org member", func(t *testing.T) {
		groups, _, orgDID := newTestGroup(t, "did:web:example.did.com")
		oauthServer, server, client, _ := newSessionTestServerWithGroups(t, groups)
		oauthServer.userSessions = failingStart{UserSessions: oauthServer.userSessions}
		loc := authorizeHop(
			t,
			client,
			sessionTestAuthorizeURLWith(server.URL, orgDID.String(), withScopes),
		)
		require.Equal(t, opensocialPath, loc)

		resp, err := client.PostForm(
			server.URL+"/oauth/opensocial",
			url.Values{"handle": {"admin.example.com"}},
		)
		require.NoError(t, err)
		followToConsent(t, client, resp)

		requireConsentReady(t, client, server.URL)
		require.Nil(t, jarSession(t, client, server.URL))
	})
}

// unresolvable is a directory in which gone no longer resolves and, when
// err is set, every other DID lookup fails with it.
type unresolvable struct {
	identity.Directory
	gone syntax.DID
	err  error
}

func (d unresolvable) LookupDID(ctx context.Context, did syntax.DID) (*identity.Identity, error) {
	if did == d.gone {
		return nil, fmt.Errorf("%w: PLC directory 404", identity.ErrDIDNotFound)
	}
	if d.err != nil {
		return nil, d.err
	}
	return d.Directory.LookupDID(ctx, did)
}

// TestAuthorizeUnresolvableSessionAccountEndsSession: a session whose
// account no longer resolves (deleted or tombstoned) can't vouch for it.
func TestAuthorizeUnresolvableSessionAccountEndsSession(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	alice := jarSession(t, client, server.URL)
	require.NotNil(t, alice)
	oauthServer.directory = unresolvable{Directory: oauthServer.directory, gone: "did:plc:alice"}

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, "did:plc:alice", withScopes),
	)

	require.True(
		t,
		strings.HasPrefix(loc, pds.Server.URL),
		"should go to the provider, got %s",
		loc,
	)
	_, ok := readSession(t, oauthServer, alice.Value)
	require.False(t, ok, "the session should be ended")
}

// TestAuthorizeSessionLookupErrorKeepsSession: when the account can't be
// looked up for another reason, the request takes the provider login and
// the session is kept.
func TestAuthorizeSessionLookupErrorKeepsSession(t *testing.T) {
	oauthServer, server, client, pds := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	alice := jarSession(t, client, server.URL)
	require.NotNil(t, alice)
	oauthServer.directory = unresolvable{
		Directory: oauthServer.directory,
		err:       fmt.Errorf("%w: PLC directory status 503", identity.ErrDIDResolutionFailed),
	}

	loc := authorizeHop(
		t,
		client,
		sessionTestAuthorizeURLWith(server.URL, "did:plc:alice", withScopes),
	)

	require.True(
		t,
		strings.HasPrefix(loc, pds.Server.URL),
		"should go to the provider, got %s",
		loc,
	)
	_, ok := readSession(t, oauthServer, alice.Value)
	require.True(t, ok, "the session should be kept")
}

// TestOrgSignInUnresolvableMemberKeepsSession: an org sign-in never ends the
// session (see sessionAs), even for an account that no longer resolves, but
// does not use it either.
func TestOrgSignInUnresolvableMemberKeepsSession(t *testing.T) {
	oauthServer, server, client, pds := orgSignInTest(t, "did:plc:alice")
	alice := jarSession(t, client, server.URL)
	oauthServer.directory = unresolvable{Directory: oauthServer.directory, gone: "did:plc:alice"}
	calls := pds.AuthorizeCalls.Load()

	code, loc := postOrgSignIn(t, client, server.URL, "did:plc:alice")

	require.Equal(t, http.StatusSeeOther, code)
	require.True(
		t,
		strings.HasPrefix(loc, pds.Server.URL),
		"should go to the provider, got %s",
		loc,
	)
	require.Equal(t, calls+1, pds.AuthorizeCalls.Load())
	_, ok := readSession(t, oauthServer, alice.Value)
	require.True(t, ok, "the session should be kept")
}

// TestOrgSignInNoScopesWithSessionShowsConsent: an org sign-in for no
// scopes that the member's session stood in for still asks the member.
func TestOrgSignInNoScopesWithSessionShowsConsent(t *testing.T) {
	groups, _, orgDID := newTestGroup(t, "did:plc:alice")
	_, server, client, pds := newSessionTestServerWithGroups(
		t,
		onlyMembers{Groups: groups, members: []syntax.DID{"did:plc:alice"}},
	)
	signIn(t, client, server.URL, "did:plc:alice")
	forgetRememberedLogin(t, client, server.URL)
	require.Equal(
		t,
		opensocialPath,
		authorizeHop(t, client, sessionTestAuthorizeURL(server.URL, orgDID.String())),
	)
	calls := pds.AuthorizeCalls.Load()

	code, loc := postOrgSignIn(t, client, server.URL, "did:plc:alice")

	require.Equal(t, http.StatusSeeOther, code)
	require.Equal(t, consentPath, loc)
	require.Equal(t, calls, pds.AuthorizeCalls.Load())
}

// failingEnd is a UserSessions whose End fails.
type failingEnd struct {
	UserSessions
}

func (failingEnd) End(context.Context, http.ResponseWriter, *http.Request) error {
	return errors.New("store down")
}

// TestForgetLoginClearsHintWhenEndFails: the login hint is forgotten even
// when the session can't be ended.
func TestForgetLoginClearsHintWhenEndFails(t *testing.T) {
	oauthServer, server, client, _ := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	oauthServer.userSessions = failingEnd{UserSessions: oauthServer.userSessions}

	resp, err := client.Post(server.URL+"/forget", "", http.NoBody)
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	var cleared bool
	for _, c := range resp.Cookies() {
		if c.Name == LoginHintCookieName {
			cleared = c.MaxAge < 0
		}
	}
	require.True(t, cleared, "should still expire the login hint")
}

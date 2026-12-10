package oauthserver

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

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
// that does not follow redirects. The /ui-api paths are added to the mux in
// newSessionTestServerWithGroups as their handlers land.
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
	clientID := "http://localhost/?redirect_uri=" + url.QueryEscape(sessionTestRedirectURI)
	return base + "/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {sessionTestRedirectURI},
		"state":                 {"test-state"},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(oauth2.GenerateVerifier())},
		"code_challenge_method": {"S256"},
		"login_hint":            {loginHint},
	}.Encode()
}

// signIn drives /authorize?login_hint=<handle> through the provider callback
// to completion and returns the final response.
func signIn(t *testing.T, client *http.Client, base string, handle string) *http.Response {
	t.Helper()
	resp, err := client.Get(sessionTestAuthorizeURL(base, handle))
	require.NoError(t, err)
	return followToClient(t, client, resp)
}

// followToClient follows resp's redirects until one leaves for the client's
// redirect URI, and returns that response, its body closed.
func followToClient(t *testing.T, client *http.Client, resp *http.Response) *http.Response {
	t.Helper()
	for range 10 {
		_ = resp.Body.Close()
		require.Equal(t, http.StatusSeeOther, resp.StatusCode, "sign-in stopped early")
		loc, err := resp.Location()
		require.NoError(t, err)
		if strings.HasPrefix(loc.String(), sessionTestRedirectURI) {
			require.NotEmpty(t, loc.Query().Get("code"), "sign-in should finish with a code")
			return resp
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
	memberDID := syntax.DID("did:web:example.did.com") // the dummy directory resolves any handle to this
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

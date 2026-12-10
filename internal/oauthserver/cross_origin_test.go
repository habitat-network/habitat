package oauthserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// postFrom POSTs form to base+path with the headers a browser sends for a
// request from a page at origin, whose relation to base is fetchSite, and
// returns the response's status and Location.
func postFrom(
	t *testing.T,
	client *http.Client,
	base, path, origin, fetchSite string,
	form url.Values,
) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, base+path, strings.NewReader(form.Encode()),
	)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.Header.Set("Sec-Fetch-Site", fetchSite)
	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// TestConsentRefusesCrossSitePost: a page on another site can open
// /oauth/authorize for a browser with a pear session, which signs the request
// in, but it cannot then approve it with a forged form post.
func TestConsentRefusesCrossSitePost(t *testing.T) {
	_, server, client, _ := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	forgetRememberedLogin(t, client, server.URL)
	loc := authorizeHop(t, client, sessionTestAuthorizeURLWith(server.URL, "", withScopes))
	require.Equal(t, consentPath, loc)

	status, loc := postFrom(
		t, client, server.URL, "/oauth/consent", "https://evil.example", "cross-site", nil,
	)

	require.Equal(t, http.StatusForbidden, status)
	require.Empty(t, loc, "no code may leave for the client")

	status, loc = postFrom(t, client, server.URL, "/oauth/consent", server.URL, "same-origin", nil)

	require.Equal(t, http.StatusSeeOther, status)
	require.True(t, strings.HasPrefix(loc, sessionTestRedirectURI), "got %s", loc)
	u, err := url.Parse(loc)
	require.NoError(t, err)
	require.NotEmpty(t, u.Query().Get("code"), "pear's own consent page still approves")
}

// TestStateChangingEndpointsRefuseCrossSitePosts: every POST that acts on
// the browser's sign-in refuses one sent from another site, before doing
// anything.
func TestStateChangingEndpointsRefuseCrossSitePosts(t *testing.T) {
	oauthServer, server, client, _ := newSessionTestServer(t)
	signIn(t, client, server.URL, "did:plc:alice")
	alice := jarSession(t, client, server.URL)
	require.NotNil(t, alice)

	for _, path := range []string{
		"/oauth/consent",
		"/oauth/opensocial",
		MCPAuthorizeSubmitPath,
		"/forget",
	} {
		for _, site := range []string{"cross-site", "same-site"} {
			status, _ := postFrom(
				t, client, server.URL, path, "https://evil.example", site,
				url.Values{"handle": {"did:plc:alice"}},
			)
			require.Equal(t, http.StatusForbidden, status, "%s from %s", path, site)
		}
	}
	// An old browser sends only Origin.
	status, _ := postFrom(t, client, server.URL, "/forget", "https://evil.example", "", nil)
	require.Equal(t, http.StatusForbidden, status)

	_, ok := readSession(t, oauthServer, alice.Value)
	require.True(t, ok, "a cross-site forget-login must not end the session")
}

// TestOpensocialRefusesHead: HEAD is a safe method that cross-origin checks
// let through, so it must not run the sign-in a POST does.
func TestOpensocialRefusesHead(t *testing.T) {
	oauthServer, server, client, pds := orgSignInTest(t, "did:plc:alice")
	calls := pds.AuthorizeCalls.Load()

	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodHead,
		server.URL+"/oauth/opensocial?handle=did:plc:alice",
		http.NoBody,
	)
	require.NoError(t, err)
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	require.Empty(t, resp.Header.Get("Location"))
	require.Equal(t, calls, pds.AuthorizeCalls.Load(), "the provider should not be asked")
	r := httptest.NewRequest(http.MethodGet, server.URL, http.NoBody)
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	for _, c := range client.Jar.Cookies(u) {
		r.AddCookie(c)
	}
	cookie, err := oauthServer.sessionStore.Get(r, sessionName)
	require.NoError(t, err)
	require.NotContains(t, cookie.Values, loginProofCookie, "no login proof may be written")
}

// TestCreateGroupRefusesCrossSitePost: the create-group form can't be
// submitted from another site's page.
func TestCreateGroupRefusesCrossSitePost(t *testing.T) {
	oauthServer, _, _, pds := newSessionTestServer(t)
	creator := &fakeCreator{}
	oauthServer.groupCreator = creator
	form := url.Values{
		"handle": {"gardeners"}, "displayName": {"Gardeners"}, "creator": {"alice.example.com"},
	}
	r := httptest.NewRequest(
		http.MethodPost, "/oauth/create-group", strings.NewReader(form.Encode()),
	)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "https://evil.example")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()

	oauthServer.HandleCreateGroup(rec, r)

	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Zero(t, pds.AuthorizeCalls.Load())
	require.Empty(t, creator.created)
}

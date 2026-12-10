package oauthserver

import (
	"net/http"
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

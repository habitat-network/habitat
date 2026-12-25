package authorize

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/oauthserver"
)

const (
	testPerson  = "did:web:example.did.com"
	testAnother = "did:web:another.example.com"
)

// authorizeURL is a link to the authorization endpoint with the pushed
// request's parameters, and extra.
func authorizeURL(t *testing.T, pushed string, extra url.Values) string {
	t.Helper()
	u, err := url.Parse(pushed)
	require.NoError(t, err)
	q := u.Query()
	for k, v := range extra {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// approveRequest approves the request and returns where the client is sent.
func approveRequest(t *testing.T, b *testBrowser, request string) *url.URL {
	t.Helper()
	res := b.inertiaPostJSON(consentPath, map[string]any{"request": request})
	loc, err := url.Parse(res.header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	require.NotEmpty(t, loc.Host, res.body)
	return loc
}

// A pushed request is used as it was pushed, whatever else the URL says.
func TestPushedRequestIgnoresURLParameters(t *testing.T) {
	f := newBrowserFixture(t)
	flow := f.newFlow("state-aaaa")
	extra := url.Values{
		"response_type":         {"code"},
		"response_mode":         {"fragment"},
		"redirect_uri":          {"https://elsewhere.example/callback"},
		"login_hint":            {testAnother},
		"scope":                 {"atproto transition:generic"},
		"state":                 {"another-state"},
		"prompt":                {"login"},
		"code_challenge":        {"another-challenge"},
		"code_challenge_method": {"plain"},
	}

	check := func(t *testing.T, b *testBrowser, page landing) {
		t.Helper()
		require.Equal(t, consentPath, page.url.Path, page.body)
		request := requestOf(t, page.url)
		stored, err := f.o.LoadRequest(t.Context(), request)
		require.NoError(t, err)
		require.Equal(t, testPerson, stored.GetSession().GetSubject())
		require.Equal(t, fosite.Arguments{"atproto"}, stored.GetRequestedScopes())
		require.Empty(t, stored.GetRequestForm().Get("prompt"))

		loc := approveRequest(t, b, request)
		require.Equal(t, f.app.redirectURI(), loc.Scheme+"://"+loc.Host+loc.Path)
		require.Equal(t, flow.state, loc.Query().Get("state"))
		// The code still needs the verifier of the pushed challenge.
		require.NotEmpty(t, f.exchange(t, flow, loc.Query().Get("code")).AccessToken)
	}
	t.Run("GET", func(t *testing.T) {
		b := newTestBrowser(t, f.srv)
		check(t, b, b.get(authorizeURL(t, f.par(t, flow), extra)))
	})
	t.Run("POST", func(t *testing.T) {
		b := newTestBrowser(t, f.srv)
		pushed := f.par(t, flow)
		u, err := url.Parse(authorizeURL(t, pushed, extra))
		require.NoError(t, err)
		res := b.post("/oauth/authorize", u.Query())
		require.Equal(t, http.StatusMethodNotAllowed, res.status, res.body)
		// The refused POST changed nothing about the pushed request.
		check(t, b, b.get(pushed))
	})
}

// The client is sent to the redirect URI that was validated, also when the
// request left it to its registration.
func TestRequestWithoutRedirectURIUsesTheRegisteredOne(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	flow := f.newFlow("state-aaaa")
	flow.config.RedirectURL = ""
	page := b.get(flow.config.AuthCodeURL(
		flow.state,
		oauth2.S256ChallengeOption(flow.verifier),
		oauth2.SetAuthURLParam("login_hint", testPerson),
	))
	require.Equal(t, consentPath, page.url.Path, page.body)

	loc := approveRequest(t, b, requestOf(t, page.url))
	require.Equal(t, f.app.redirectURI(), loc.Scheme+"://"+loc.Host+loc.Path)
}

func TestMCPAuthorizeRefusesRequestURI(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	start := f.par(t, f.newFlow("state-aaaa"))
	u, err := url.Parse(start)
	require.NoError(t, err)

	res := b.get(oauthserver.MCPAuthorizePath + "?" + u.RawQuery)
	require.Equal(t, http.StatusBadRequest, res.status)
	require.Contains(t, res.body, "invalid_request")

	page := b.get(start)
	require.Equal(t, consentPath, page.url.Path, "the pushed request is still there")
}

// An authorization code names no request: the authorization endpoint can't
// find it, and it stays for whoever approved it.
func TestAuthorizationCodeIsNotARequest(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	flow := f.newFlow("state-aaaa")
	page := b.get(f.par(t, flow))
	approved := b.inertiaPostJSON(
		consentPath, map[string]any{"request": requestOf(t, page.url)},
	)
	loc, err := url.Parse(approved.header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	code := loc.Query().Get("code")
	require.NotEmpty(t, code, approved.body)
	signature := code[strings.LastIndex(code, ".")+1:]

	for _, uri := range []string{signature, "code/" + signature} {
		for name, res := range map[string]landing{
			"authorize": b.step("/oauth/authorize?" + url.Values{"request_uri": {uri}}.Encode()),
			"account page": b.inertiaPost(accountPath, url.Values{
				"request": {uri}, "handle": {testAnother},
			}),
		} {
			// Not fatal, so that a failure also shows whose token comes out.
			if res.status != http.StatusBadRequest {
				t.Errorf("%s of request %q: status %d, want 400", name, uri, res.status)
			}
		}
	}

	info, ok, err := f.o.ValidateRaw(t.Context(), f.exchange(t, flow, code).AccessToken)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "did:web:example.did.com", info.Subject.String())
}

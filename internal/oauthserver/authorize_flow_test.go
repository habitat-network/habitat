package oauthserver

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// These hold for what a person or an app sees when a page is loaded or a form
// sent more than once, however pear stores the request in between.

func TestReloadingAuthorizeCarriesOn(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	flow := f.newFlow("client-state")
	start := f.par(t, flow)
	redirectOf(t, b.step(start))

	// The person reloads and finishes the sign-in the second load started.
	consent := b.get(redirectOf(t, b.step(start)).String())
	require.Equal(t, http.StatusOK, consent.status, consent.body)
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	done := b.post("/oauth/consent", url.Values{"request": {requestOf(t, consent.url)}})

	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)
	require.Equal(t, flow.state, f.app.callbacks[0].Get("state"))
	require.NotEmpty(t, f.exchange(t, flow, f.app.callbacks[0].Get("code")).AccessToken)
}

// Signing in to one app must not let the same browser approve another.
func TestTwoRequestsFromOneBrowserAreApart(t *testing.T) {
	first := newBrowserFixture(t)
	second := first
	second.app = newTestClientApp(t, "atproto")
	b := newTestBrowser(t, first.srv)

	flowA, flowB := first.newFlow("state-aaaa"), second.newFlow("state-bbbb")
	toProviderA := redirectOf(t, b.step(first.par(t, flowA)))
	startB, err := url.Parse(second.par(t, flowB))
	require.NoError(t, err)
	toProviderB := redirectOf(t, b.step(startB.String()))
	requestB := startB.Query().Get("request_uri")

	consentA := b.get(toProviderA.String())
	require.Equal(t, consentPath, consentA.url.Path, consentA.body)

	requireError(b, pagePath(consentPath, requestB), http.StatusUnauthorized, msgNotSignedIn)
	refused := b.post("/oauth/consent", url.Values{"request": {requestB}})
	require.Equal(t, http.StatusUnauthorized, refused.status, refused.body)
	require.Empty(t, second.app.callbacks)

	done := b.post("/oauth/consent", url.Values{"request": {requestOf(t, consentA.url)}})
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, first.app.callbacks, 1)
	require.Empty(t, second.app.callbacks)

	// The second request is still waiting for its own sign-in.
	consentB := b.get(toProviderB.String())
	require.Equal(t, consentPath, consentB.url.Path, consentB.body)
	done = b.post("/oauth/consent", url.Values{"request": {requestOf(t, consentB.url)}})
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, second.app.callbacks, 1)
	require.NotEmpty(t, second.exchange(t, flowB, second.app.callbacks[0].Get("code")).AccessToken)
}

func TestDoubleSubmitOfConsent(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	consent := b.get(f.par(t, f.newFlow("client-state")))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	form := url.Values{"request": {requestOf(t, consent.url)}}
	done := b.post("/oauth/consent", form)
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)
	require.NotEmpty(t, f.app.callbacks[0].Get("code"))

	again := b.post("/oauth/consent", form)

	require.Equal(t, http.StatusBadRequest, again.status, again.body)
	require.Empty(t, again.url.Query().Get("code"))
	require.Len(t, f.app.callbacks, 1, "the app hears nothing more")
}

func TestDoubleSubmitOfCreateGroup(t *testing.T) {
	creator := &fakeCreator{}
	b, request, firstProvider := startGroupCreate(t, creator)
	again := b.inertiaPost("/oauth/create-group", url.Values{
		"request":     {request},
		"creator":     {"alice.example.com"},
		"handle":      {"gardeners"},
		"displayName": {"Gardeners"},
	})
	require.Equal(t, http.StatusConflict, again.status, again.body)

	requireAtConsent(t, b, again.header.Get("X-Inertia-Location"), request)
	require.Len(t, creator.created, 1)

	// Nor does the first submit's sign-in, finished late, make another.
	late := b.get(firstProvider)
	require.Equal(t, b.base, late.url.Scheme+"://"+late.url.Host)
	require.Less(t, late.status, http.StatusInternalServerError, late.body)
	require.Len(t, creator.created, 1)
}

func TestUnknownPARHintIsRefused(t *testing.T) {
	// The session fixture's directory knows only its own handles.
	f := newSessionFixture(t)
	flow := f.newFlow("client-state")

	res, err := f.srv.Client().PostForm(f.srv.URL+"/oauth/par", url.Values{
		"client_id":             {f.app.clientID()},
		"redirect_uri":          {f.app.redirectURI()},
		"response_type":         {"code"},
		"scope":                 {"atproto"},
		"state":                 {flow.state},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(flow.verifier)},
		"code_challenge_method": {"S256"},
		"login_hint":            {unknownHandle},
	})

	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	var out struct {
		Error      string `json:"error"`
		RequestURI string `json:"request_uri"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
	require.Equal(t, http.StatusBadRequest, res.StatusCode)
	// pear's own error name, not OAuth's invalid_request.
	require.Equal(t, "InvalidRequest", out.Error)
	require.Empty(t, out.RequestURI)
}

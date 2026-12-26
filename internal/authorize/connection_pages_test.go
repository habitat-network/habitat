package authorize

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/signin"
)

const connectPagePath = "/ui/connections/connect"

// newConnectionPageFixture is a sessionFixture whose app testGroup uses, with a
// provider to connect as kind says. alice manages its credentials.
func newConnectionPageFixture(
	t *testing.T, kind credentials.ConnectKind,
) (*sessionFixture, *testutil.ConnectState) {
	t.Helper()
	app := newTestClientApp(t, "atproto")
	state := &testutil.ConnectState{StartURL: "https://idp.example/auth?state=s1"}
	return newSessionFixtureWith(t, app, pearSetup{
		groups: fakeGroups{member: didA, manage: true, apps: []string{app.clientID()}},
		credentials: testutil.Store{
			ProviderInfo: map[credentials.ProviderID]credentials.Provider{
				"openai.com": {ID: "openai.com"},
			},
			Options: map[credentials.ProviderID]credentials.ConnectOption{
				"openai.com": {Kind: kind},
			},
			State: state,
		},
	}), state
}

// connectLink is the app's link for alice to connect the provider for testGroup.
func (f *sessionFixture) connectLink() string {
	return connectPagePath + "?" + url.Values{
		"provider": {"openai.com"}, "org": {testGroup.String()}, "owner": {"org"},
		"login_hint": {didA.String()},
		"client_id":  {f.app.clientID()}, "return_to": {f.app.redirectURI()},
	}.Encode()
}

// openSignedOut opens link in b, where nobody is signed in, signs alice in, and
// returns the page's URL.
func (f *sessionFixture) openSignedOut(t *testing.T, b *testBrowser, link string) string {
	t.Helper()
	signIn := redirectOf(t, b.step(link))
	require.Equal(t, signin.PagePath, signIn.Path)
	back := redirectOf(t, f.finishSignIn(t, b, signIn.Query().Get("return"), didA.String()))
	require.Equal(t, connectPagePath, back.Path)
	return back.String()
}

// An app's link to the connection page works from signed out to back at the
// app, through pear's own sign-in and its lookup of the app's client.
func TestConnectionPageThroughTheServer(t *testing.T) {
	f, state := newConnectionPageFixture(t, credentials.ConnectForm)
	b := newTestBrowser(t, f.srv)

	page := f.openSignedOut(t, b, f.connectLink())

	app, err := url.Parse(f.app.redirectURI())
	require.NoError(t, err)
	b.visit(page).
		AssertInertia("connections/connect").
		AssertProp("person.did", didA.String()).
		AssertProp("returnHost", app.Host)
	res := b.inertiaPostJSON(page, map[string]string{"name": "work"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, f.app.redirectURI()+"?connection=newwork&provider=openai.com",
		res.header.Get("X-Inertia-Location"))
	require.Len(t, state.Forms, 1)
}

// The same by way of the provider's own site.
func TestConnectionPageByRedirectThroughTheServer(t *testing.T) {
	f, state := newConnectionPageFixture(t, credentials.ConnectRedirect)
	b := newTestBrowser(t, f.srv)
	page := f.openSignedOut(t, b, f.connectLink())

	res := b.inertiaPostJSON(page, map[string]string{"name": "work"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, state.StartURL, res.header.Get("X-Inertia-Location"))

	finish := redirectOf(t, b.step("/oauth/credential-callback?state=s1&code=abc"))
	back := b.step(finish.String())
	require.Equal(t, http.StatusFound, back.status, back.body)
	require.Equal(t, f.app.redirectURI()+"?connection=oauth1&provider=openai.com",
		back.header.Get("Location"))
	require.Len(t, state.Completes, 1)
}

// Someone signed in for an app's request is signed in for the pages.
func TestConnectionPageAfterAuthorizing(t *testing.T) {
	f, _ := newConnectionPageFixture(t, credentials.ConnectForm)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)

	b.visit(f.connectLink()).
		AssertInertia("connections/connect").
		AssertProp("person.did", didA.String())
}

// The other way round they aren't: an app's request takes a sign-in of its own.
func TestConnectionPageSignInDoesNotAuthorize(t *testing.T) {
	f, _ := newConnectionPageFixture(t, credentials.ConnectForm)
	b := newTestBrowser(t, f.srv)
	b.visit(f.openSignedOut(t, b, f.connectLink())).AssertInertia("connections/connect")

	at := f.authorizeURL(f.newFlow("client-state"), didA)
	for !strings.HasPrefix(at, f.pds.Server.URL) {
		res := b.step(at)
		loc, err := res.url.Parse(res.header.Get("Location"))
		require.NoError(t, err)
		require.NotEqual(t, consentPath, loc.Path)
		require.NotEmpty(t, res.header.Get("Location"), "stopped at %s: %s", res.url, res.body)
		at = loc.String()
	}
}

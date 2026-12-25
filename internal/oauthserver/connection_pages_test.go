package oauthserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/signin"
)

// An app's link to the connection page works from signed out to back at the
// app, through the server's own sign-in, groups and clients.
func TestConnectionPageThroughTheServer(t *testing.T) {
	f := newSessionFixture(t)
	state := &testutil.ConnectState{}
	groups := fakeGroups{member: didA, manage: true, apps: []string{f.app.clientID()}}
	f.o.connections = connections.New(
		testutil.Store{
			ProviderInfo: map[credentials.ProviderID]credentials.Provider{
				"openai.com": {ID: "openai.com"},
			},
			Options: map[credentials.ProviderID]credentials.ConnectOption{
				"openai.com": {Kind: credentials.ConnectForm},
			},
			State: state,
		},
		nil, groups, apps{f.o}, consents{f.o}, f.o.signin, keyval_testutil.New(t), f.o.issuer,
	)
	f.o.groups = groups
	// The provider sends people back to f.srv, so that is what serves the pages.
	f.srv.Config.Handler = newOAuthTestServer(t, f.o, nil).Config.Handler
	b := newTestBrowser(t, f.srv)
	page := "/ui/connections/connect?" + url.Values{
		"provider": {"openai.com"}, "org": {testGroup.String()}, "owner": {"org"},
		"login_hint": {didA.String()},
		"client_id":  {f.app.clientID()}, "return_to": {f.app.redirectURI()},
	}.Encode()

	signIn := redirectOf(t, b.step(page))
	require.Equal(t, signin.PagePath, signIn.Path)
	callback := f.finishSignIn(t, b, signIn.Query().Get("return"), didA.String())
	back := redirectOf(t, callback)
	require.Equal(t, "/ui/connections/connect", back.Path)

	app, err := url.Parse(f.app.redirectURI())
	require.NoError(t, err)
	b.visit(back.String()).
		AssertInertia("connections/connect").
		AssertProp("person.did", didA.String()).
		AssertProp("returnHost", app.Host)
	res := b.inertiaPostJSON(back.String(), map[string]string{"name": "work"})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Equal(t, f.app.redirectURI()+"?connection=newwork&provider=openai.com",
		res.header.Get("X-Inertia-Location"))
	require.Len(t, state.Forms, 1)
}

func TestAppsRedirectURIs(t *testing.T) {
	f := newBrowserFixture(t)
	fetches := 0
	unused := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		fetches++
	}))
	t.Cleanup(unused.Close)
	f.o.groups = fakeGroups{apps: []string{f.app.clientID(), "unknown-app"}}
	a := apps{f.o}

	got, err := a.RedirectURIs(t.Context(), testGroup, f.app.clientID())
	require.NoError(t, err)
	require.Equal(t, []string{f.app.redirectURI()}, got)

	_, err = a.RedirectURIs(t.Context(), testGroup, "unknown-app")
	require.Error(t, err)

	// Anyone can put any URL in a link, so an unused app's isn't fetched.
	got, err = a.RedirectURIs(t.Context(), testGroup, unused.URL+"/client.json")
	require.NoError(t, err)
	require.Empty(t, got)
	require.Zero(t, fetches)
}

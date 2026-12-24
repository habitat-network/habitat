package oauthserver

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// signInAs runs a standalone sign-in in b as handle, returning to ret, and
// returns where it ended.
func signInAs(t *testing.T, b *testBrowser, handle, ret string) landing {
	t.Helper()
	b.visit(signInPath(ret, ""))
	res := b.inertiaPostJSON(sessionSignInPath, map[string]string{"return": ret, "handle": handle})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	return b.get(res.header.Get("X-Inertia-Location"))
}

// signedInAs is who the sign-in page says b is signed in as, "" for no one.
func signedInAs(t *testing.T, b *testBrowser) string {
	t.Helper()
	return b.visit(sessionSignInPath).Prop[string]("signedInAs")
}

// sessionCookie is the pear_session cookie b holds now.
func sessionCookie(t *testing.T, b *testBrowser) string {
	t.Helper()
	for _, c := range b.step(sessionSignInPath).cookies {
		if c.Name == "pear_session" {
			return c.Value
		}
	}
	require.Fail(t, "no session cookie")
	return ""
}

func TestSessionSignInReturnsAndRegenerates(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	before := sessionCookie(t, b)
	require.Empty(t, signedInAs(t, b))

	landed := signInAs(t, b, testCreator.String(), "/ui/session/sign-in?x=1")
	require.Equal(t, http.StatusOK, landed.status, landed.body)
	require.Equal(t, "/ui/session/sign-in?x=1", landed.url.RequestURI())

	require.Equal(t, "example.handle.com", signedInAs(t, b))
	require.NotEqual(t, before, sessionCookie(t, b), "signing in changes the session ID")
}

func TestSessionPlantedIDNeverBecomesSignedIn(t *testing.T) {
	f := newBrowserFixture(t)
	attacker := newTestBrowser(t, f.srv)
	planted := sessionCookie(t, attacker)

	// A sibling site plants the attacker's session ID in the victim's
	// browser, and the victim signs in.
	victim := newTestBrowser(t, f.srv)
	victim.client.SetCookie("pear_session", planted)
	signInAs(t, victim, testCreator.String(), "/")
	require.Equal(t, "example.handle.com", signedInAs(t, victim))

	require.Empty(t, signedInAs(t, attacker), "the planted ID stays anonymous")
}

func TestSessionAuthorizationFlowSignsIn(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	flow := f.newFlow("client-state")

	consent := b.get(f.par(t, flow))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	done := b.post("/oauth/consent", url.Values{"request": {requestOf(t, consent.url)}})
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1, "the flow finishes across the new session ID")
	require.Equal(t, "example.handle.com", signedInAs(t, b))
}

func TestSessionAbsoluteLimit(t *testing.T) {
	f := newBrowserFixture(t)
	now := time.Now()
	f.o.now = func() time.Time { return now }
	b := newTestBrowser(t, f.srv)
	signInAs(t, b, testCreator.String(), "/")

	now = now.Add(signedInLifetime - time.Minute)
	require.NotEmpty(t, signedInAs(t, b))
	now = now.Add(time.Minute)
	require.Empty(t, signedInAs(t, b), "12 hours after signing in, whatever the activity")
}

func TestSessionSignOut(t *testing.T) {
	// Signed in, with an authorization flow at its consent page.
	c := newCredentialConsent(
		t, fakeGroups{held: []string{"atproto", connectScope}}, fakeCredentials{}, connectScope,
	)
	b := c.b
	require.NotEmpty(t, signedInAs(t, b))

	out := b.inertiaPostJSON(sessionSignOutPath, map[string]string{"return": "//evil.example"})
	require.Equal(t, http.StatusConflict, out.status, out.body)
	require.Equal(t, "/", out.header.Get("X-Inertia-Location"))
	cleared := false
	for _, c := range out.cookies {
		if c.Name == LoginHintCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	require.True(t, cleared, "the login hint is forgotten")

	require.Empty(t, signedInAs(t, b))
	res := b.step(pagePath(consentPath, c.request))
	require.Equal(t, http.StatusBadRequest, res.status, "signing out ends the flow")
}

func TestSessionSignOutNeedsCSRF(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	signInAs(t, b, testCreator.String(), "/")
	req := b.newRequest(http.MethodPost, sessionSignOutPath, url.Values{"return": {"/"}})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	require.Equal(t, http.StatusForbidden, b.do(req, false).status)
	require.NotEmpty(t, signedInAs(t, b))
}

func TestSessionGroupCannotSignIn(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	b.visit(sessionSignInPath)
	res := b.inertiaPostJSON(sessionSignInPath, map[string]string{
		"return": "/", "handle": testGroup.String(),
	})
	require.Equal(t, http.StatusFound, res.status, res.body)
	require.Empty(t, signedInAs(t, b))
}

func TestSafeReturn(t *testing.T) {
	for in, want := range map[string]string{
		"/ui/connections/connect?provider=x": "/ui/connections/connect?provider=x",
		"/":                                  "/",
		"":                                   "/",
		"//evil.example":                     "/",
		`/\evil.example`:                     "/",
		"https://evil.example":               "/",
		`\\evil`:                             "/",
		"evil.example/path":                  "/",
		"javascript:alert(1)":                "/",
	} {
		require.Equal(t, want, safeReturn(in), in)
	}
}

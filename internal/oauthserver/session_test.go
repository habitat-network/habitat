package oauthserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
	"go.opentelemetry.io/otel/metric/noop"
	"golang.org/x/oauth2"

	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/webui"
)

const testSessionBase = "https://pear.test"

// browserIDRecorder serves routes that note the browser ID each request saw,
// without putting it in the response.
type browserIDRecorder struct {
	ui  *webui.UI
	ids []BrowserID
}

func newBrowserIDRecorder(t *testing.T) *browserIDRecorder {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ui", ".vite"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "ui", ".vite", "manifest.json"), []byte(testUIManifest), 0o644,
	))
	rec := &browserIDRecorder{}
	// route records the browser ID and then does to the session what after does.
	route := func(after func(r *web.Request)) func(*web.Request) *web.Response {
		return func(r *web.Request) *web.Response {
			id, err := browserOf(r)
			if err != nil {
				return web.Fail(fmt.Errorf("browser id: %w", err))
			}
			rec.ids = append(rec.ids, id)
			after(r)
			return web.Text("ok")
		}
	}
	ui, err := webui.New(webui.Options{
		Sessions:  webui.KeyvalSessions(keyval_testutil.New(t), 30*time.Minute),
		PublicDir: dir,
		Routes: func(rt *routing.Router) {
			rt.Get("/ui/id", route(func(*web.Request) {}))
			rt.Get("/ui/regenerate", route(func(r *web.Request) { r.Session().Regenerate() }))
			rt.Get("/ui/invalidate", route(func(r *web.Request) { r.Session().Invalidate() }))
		},
	})
	require.NoError(t, err)
	rec.ui = ui
	return rec
}

// A flow started before the session ID changes still belongs to the browser.
func TestBrowserIDSurvivesRegenerate(t *testing.T) {
	rec := newBrowserIDRecorder(t)
	client := webtest.New(t, rec.ui)

	before := client.Get(testSessionBase + "/ui/id").AssertOK().Cookie("pear_session")
	after := client.Get(testSessionBase + "/ui/regenerate").AssertOK().Cookie("pear_session")
	client.Get(testSessionBase + "/ui/id").AssertOK()

	require.NotNil(t, before)
	require.NotNil(t, after)
	require.NotEqual(t, before.Value, after.Value)
	require.Len(t, rec.ids, 3)
	require.NotEmpty(t, rec.ids[0])
	require.Equal(t, rec.ids[0], rec.ids[1])
	require.Equal(t, rec.ids[0], rec.ids[2])
}

func TestBrowserIDDiffersPerBrowser(t *testing.T) {
	rec := newBrowserIDRecorder(t)

	webtest.New(t, rec.ui).Get(testSessionBase + "/ui/id").AssertOK()
	webtest.New(t, rec.ui).Get(testSessionBase + "/ui/id").AssertOK()

	require.Len(t, rec.ids, 2)
	require.NotEqual(t, rec.ids[0], rec.ids[1])
}

func TestBrowserIDGoneAfterInvalidate(t *testing.T) {
	rec := newBrowserIDRecorder(t)
	client := webtest.New(t, rec.ui)

	client.Get(testSessionBase + "/ui/invalidate").AssertOK()
	client.Get(testSessionBase + "/ui/id").AssertOK()

	require.Len(t, rec.ids, 2)
	require.NotEmpty(t, rec.ids[1])
	require.NotEqual(t, rec.ids[0], rec.ids[1])
}

func TestBrowserIDNotInResponse(t *testing.T) {
	rec := newBrowserIDRecorder(t)
	client := webtest.New(t, rec.ui)

	first := client.Get(testSessionBase + "/ui/id").AssertStatus(http.StatusOK)
	second := client.Get(testSessionBase + "/ui/id").AssertStatus(http.StatusOK)

	require.Len(t, rec.ids, 2)
	id := string(rec.ids[0])
	require.NotEmpty(t, id)
	for _, res := range []*webtest.Response{first, second} {
		require.NotContains(t, res.Body, id)
		require.NotContains(t, fmt.Sprint(res.Header), id)
	}
}

// anyoneProvider signs in whoever each flow asked for, so one browser can sign
// several people in.
type anyoneProvider struct {
	*login_testutil.PassthroughProvider
}

func (p anyoneProvider) Authorize(
	ctx context.Context, loginHint string,
) (string, string, string, error) {
	redirect, state, _, err := p.PassthroughProvider.Authorize(ctx, loginHint)
	return redirect, state, loginHint, err
}

func (p anyoneProvider) Exchange(
	_ context.Context, _ url.Values, providerStateKey string,
) (string, login.Profile, error) {
	return providerStateKey, login.Profile{}, nil
}

// sessionFixture is a browserFixture that signs in anyone, on a clock the test
// moves, with a test-only route noting who is signed in to a browser.
type sessionFixture struct {
	browserFixture
	sessions keyval.Store
	now      time.Time

	// What the probe route last saw.
	browser    BrowserID
	signedIn   []syntax.DID
	isSignedIn map[syntax.DID]bool
}

const probePath = "/ui/probe"

func newSessionFixture(t *testing.T) *sessionFixture {
	t.Helper()
	pds := login_testutil.NewPassthroughProvider(t)
	o, err := NewOAuthServer(
		encrypt.TestKey,
		&login.Router{Pds: anyoneProvider{pds}},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{member: didA},
		nil,
		nil,
		"",
	)
	require.NoError(t, err)
	f := &sessionFixture{sessions: keyval_testutil.New(t), now: signInStart}
	o.now = func() time.Time { return f.now }
	browser := newBrowserWith(t, f.sessions, func(rt *routing.Router) {
		o.BrowserRoutes(rt)
		rt.Get(probePath, func(r *web.Request) *web.Response {
			id, err := browserOf(r)
			if err != nil {
				return web.Fail(err)
			}
			accounts, err := o.accounts(r)
			if err != nil {
				return web.Fail(err)
			}
			f.browser, f.signedIn = id, didsOf(accounts)
			f.isSignedIn = map[syntax.DID]bool{}
			for _, did := range []syntax.DID{didA, didB} {
				ok, err := o.isSignedIn(r, did)
				if err != nil {
					return web.Fail(err)
				}
				f.isSignedIn[did] = ok
			}
			return web.Text("ok")
		})
	})
	srv := serveOAuth(t, o, browser, nil)
	pds.RedirectURI = srv.URL + "/oauth-callback"
	f.browserFixture = browserFixture{o: o, srv: srv, app: newTestClientApp(t, "atproto")}
	return f
}

// probe returns who is signed in to b.
func (f *sessionFixture) probe(t *testing.T, b *testBrowser) []syntax.DID {
	t.Helper()
	res := b.get(probePath)
	require.Equal(t, http.StatusOK, res.status, res.body)
	return f.signedIn
}

// authorizeURL starts a sign-in as did.
func (f *sessionFixture) authorizeURL(flow pkceFlow, did syntax.DID) string {
	return flow.config.AuthCodeURL(flow.state, oauth2.S256ChallengeOption(flow.verifier)) +
		"&login_hint=" + url.QueryEscape(did.String())
}

// signInAs signs did in to b, leaving the request waiting at consent.
func (f *sessionFixture) signInAs(t *testing.T, b *testBrowser, did syntax.DID) landing {
	t.Helper()
	consent := b.get(f.authorizeURL(f.newFlow("state-"+did.String()), did))
	require.Equal(t, http.StatusOK, consent.status, consent.body)
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	return consent
}

// cookieNamed returns the value of the cookie res set.
func cookieNamed(t *testing.T, res landing, name string) string {
	t.Helper()
	for _, c := range res.cookies {
		if c.Name == name {
			return c.Value
		}
	}
	require.FailNow(t, "no cookie "+name)
	return ""
}

// startSignIn takes b through a sign-in as did up to, but not including, the
// callback, and returns the first answer and the callback's URL.
func (f *sessionFixture) startSignIn(
	t *testing.T, b *testBrowser, did syntax.DID,
) (landing, string) {
	t.Helper()
	toProvider := b.step(f.authorizeURL(f.newFlow("client-state"), did))
	require.Equal(t, http.StatusSeeOther, toProvider.status, toProvider.body)
	toCallback := b.step(toProvider.header.Get("Location"))
	require.Equal(t, http.StatusSeeOther, toCallback.status, toCallback.body)
	return toProvider, toCallback.header.Get("Location")
}

func TestSignInSetsSessionAndRegenerates(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)

	started, callbackURL := f.startSignIn(t, b, didA)
	before := cookieNamed(t, started, "pear_session")
	callback := b.step(callbackURL)
	require.Equal(t, http.StatusSeeOther, callback.status, callback.body)

	require.NotEqual(t, before, cookieNamed(t, callback, "pear_session"))
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
	require.Equal(t, map[syntax.DID]bool{didA: true, didB: false}, f.isSignedIn)
}

func TestSignInKeepsOthers(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)

	f.signInAs(t, b, didA)
	f.now = f.now.Add(time.Minute)
	f.signInAs(t, b, didB)
	require.Equal(t, []syntax.DID{didB, didA}, f.probe(t, b))

	f.now = f.now.Add(time.Minute)
	f.signInAs(t, b, didA)
	require.Equal(t, []syntax.DID{didA, didB}, f.probe(t, b))
}

func TestPlantedSessionIsAnonymousAfterSignIn(t *testing.T) {
	f := newSessionFixture(t)
	victim := newTestBrowser(t, f.srv)

	started, callbackURL := f.startSignIn(t, victim, didA)
	planted := newTestBrowser(t, f.srv)
	planted.client.SetCookie("pear_session", cookieNamed(t, started, "pear_session"))
	victim.get(callbackURL)

	require.Equal(t, []syntax.DID{didA}, f.probe(t, victim))
	require.Empty(t, f.probe(t, planted))
}

func TestFlowSurvivesSignInSameTab(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	consent := f.signInAs(t, b, didA)

	done := b.post("/oauth/consent", url.Values{"request": {requestOf(t, consent.url)}})
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)
	require.NotEmpty(t, f.app.callbacks[0].Get("code"))
}

// The kernel passes a form from pear's own origin on Sec-Fetch-Site alone. A
// browser that doesn't say so is held to the session's CSRF token, which
// signing in replaces.
func TestFlowSurvivesSignInInSecondTab(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	consentA := f.signInAs(t, b, didA)
	requestA := requestOf(t, consentA.url)
	stale := cookieNamed(t, consentA, "XSRF-TOKEN")

	f.signInAs(t, b, didB)

	approve := func(token string) landing {
		req := b.newRequest(http.MethodPost, "/oauth/consent", url.Values{
			"request": {requestA}, "_token": {token},
		})
		req.Header.Set("Sec-Fetch-Site", "none")
		return b.do(req, true)
	}
	expired := approve(stale)
	require.Equal(t, http.StatusForbidden, expired.status, expired.body)
	require.Equal(t, "token-mismatch", expired.header.Get("X-Csrf-Error"))
	require.Empty(t, f.app.callbacks)

	reloaded := b.get(consentA.url.String())
	require.Equal(t, http.StatusOK, reloaded.status, reloaded.body)
	done := approve(cookieNamed(t, reloaded, "XSRF-TOKEN"))
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)
	require.NotEmpty(t, f.app.callbacks[0].Get("code"))
}

func TestSignedInExpiresAfterTwelveHoursEach(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	start := f.now

	f.signInAs(t, b, didA)
	f.now = start.Add(6 * time.Hour)
	f.signInAs(t, b, didB)
	require.Equal(t, []syntax.DID{didB, didA}, f.probe(t, b))
	browser := f.browser

	f.now = start.Add(12*time.Hour + time.Second)
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))
	require.Equal(t, browser, f.browser)

	f.now = start.Add(18*time.Hour + time.Second)
	require.Empty(t, f.probe(t, b))
}

func TestIdledOutSessionIsAnonymous(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	_, callbackURL := f.startSignIn(t, b, didA)
	sessionID := cookieNamed(t, b.step(callbackURL), "pear_session")
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
	browser := f.browser

	// What the session's 30-minute TTL would do.
	require.NoError(t, f.sessions.Delete(t.Context(), sessionID))

	require.Empty(t, f.probe(t, b))
	require.NotEqual(t, browser, f.browser)
	require.Equal(t, []syntax.DID{didA}, signedInDIDs(t, f.o.storage, browser, f.now))
}

func TestGroupSignInRecordsTheAuthorizer(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)

	landed := b.get(f.authorizeURL(f.newFlow("client-state"), testGroup))
	require.Equal(t, opensocialPath, landed.url.Path, landed.body)
	toPDS := b.inertiaPost("/oauth/opensocial", url.Values{
		"request": {requestOf(t, landed.url)},
		"handle":  {didA.String()},
	})
	require.Equal(t, http.StatusConflict, toPDS.status, toPDS.body)
	consent := b.get(toPDS.header.Get("X-Inertia-Location"))
	require.Equal(t, consentPath, consent.url.Path, consent.body)

	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

// A sign-in that can't be recorded fails: the person is not treated as signed
// in.
func TestSignInThatCannotBeSavedFails(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	_, callbackURL := f.startSignIn(t, b, didA)
	require.NoError(t, f.o.storage.db.Migrator().DropTable(&browserAccount{}))

	callback := b.step(callbackURL)
	require.Equal(t, http.StatusInternalServerError, callback.status, callback.body)
	require.Empty(t, callback.header.Get("Location"))
	require.Empty(t, f.app.callbacks)
}

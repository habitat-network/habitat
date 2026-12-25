package oauthserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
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
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

const testSessionBase = "https://pear.test"

const (
	didA = syntax.DID("did:plc:alice")
	didB = syntax.DID("did:plc:bob")
)

// signInStart is when the tests' first sign-in happens.
var signInStart = time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC)

// What package signin keeps to itself but a browser sees, written out so that
// a change there fails here.
const (
	signedInLifetime      = 12 * time.Hour
	loginHintCookieMaxAge = 30 * 24 * time.Hour
)

// chooserAccount is one person in the account chooser's props.
type chooserAccount struct {
	DID    syntax.DID `json:"did"`
	Handle string     `json:"handle"`
	Href   string     `json:"href"`
}

func didsOf(accounts []signin.Account) []syntax.DID {
	dids := []syntax.DID{}
	for _, a := range accounts {
		dids = append(dids, a.DID)
	}
	return dids
}

// browserIDRecorder serves routes that note the browser ID each request saw,
// without putting it in the response.
type browserIDRecorder struct {
	ui  *browserHandler
	ids []signin.BrowserID
}

func newBrowserIDRecorder(t *testing.T) *browserIDRecorder {
	t.Helper()
	rec := &browserIDRecorder{}
	// route records the browser ID and then does to the session what after does.
	route := func(after func(r *web.Request)) func(*web.Request) *web.Response {
		return func(r *web.Request) *web.Response {
			id := signin.Browser(r)
			rec.ids = append(rec.ids, id)
			after(r)
			return web.Text("ok")
		}
	}
	rec.ui = newBrowserWith(t, keyval_testutil.New(t), func(rt *routing.Router) {
		rt.Get("/ui/id", route(func(*web.Request) {}))
		rt.Get("/ui/regenerate", route(func(r *web.Request) { r.Session().Regenerate() }))
		rt.Get("/ui/invalidate", route(func(r *web.Request) { r.Session().Invalidate() }))
	})
	return rec
}

// A flow started before the session ID changes still belongs to the browser.
func TestBrowserIDSurvivesRegenerate(t *testing.T) {
	rec := newBrowserIDRecorder(t)
	client := webtest.New(t, rec.ui)

	before := client.Get(testSessionBase + "/ui/id").AssertOK().Cookie(webui.SessionCookie)
	after := client.Get(testSessionBase + "/ui/regenerate").AssertOK().Cookie(webui.SessionCookie)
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
	// instead, when set, is who comes back from every sign-in.
	instead *syntax.DID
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
	if *p.instead != "" {
		return p.instead.String(), login.Profile{}, nil
	}
	return providerStateKey, login.Profile{}, nil
}

// namedDirectory is the dummy directory with a handle per person, so a handle
// resolves to the one it belongs to.
type namedDirectory struct {
	identity.Directory
}

const (
	didC    = syntax.DID("did:plc:carol")
	handleA = syntax.Handle("alice.example.com")
	handleB = syntax.Handle("bob.example.com")
)

var testHandles = map[syntax.DID]syntax.Handle{didA: handleA, didB: handleB}

func (d namedDirectory) LookupDID(
	ctx context.Context, did syntax.DID,
) (*identity.Identity, error) {
	id, err := d.Directory.LookupDID(ctx, did)
	if err != nil {
		return nil, err
	}
	if handle, ok := testHandles[did]; ok {
		id.Handle = handle
	}
	return id, nil
}

func (d namedDirectory) Lookup(
	ctx context.Context, atid syntax.AtIdentifier,
) (*identity.Identity, error) {
	if did := atid.DID(); did != "" {
		return d.LookupDID(ctx, did)
	}
	for did, handle := range testHandles {
		if handle == atid.Handle() {
			return d.LookupDID(ctx, did)
		}
	}
	return nil, identity.ErrHandleNotFound
}

// sessionFixture is a browserFixture that signs in anyone, on a clock the test
// moves, with a test-only route noting who is signed in to a browser.
type sessionFixture struct {
	browserFixture
	sessions keyval.Store
	now      time.Time
	// providerSignsIn, when set, is who the provider says signed in, whoever
	// was asked for.
	providerSignsIn syntax.DID
	// storedAccounts is what storePath puts in the session as who is signed in.
	storedAccounts json.RawMessage

	// What the probe route last saw.
	browser    signin.BrowserID
	signedIn   []syntax.DID
	isSignedIn map[syntax.DID]bool
}

const (
	probePath = "/ui/probe"
	// pickPath answers with who signin.Require says a page at it acts as.
	pickPath = "/ui/pick"
	// storePath stores the fixture's storedAccounts in the session.
	storePath = "/ui/store"
)

func newSessionFixture(t *testing.T) *sessionFixture {
	t.Helper()
	pds := login_testutil.NewPassthroughProvider(t)
	f := &sessionFixture{sessions: keyval_testutil.New(t), now: signInStart}
	o, err := NewOAuthServer(
		encrypt.TestKey,
		&login.Router{Pds: anyoneProvider{pds, &f.providerSignsIn}},
		namedDirectory{pdsoauth.NewDummyDirectory("http://pds.url")},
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
	o.now = func() time.Time { return f.now }
	browser := newBrowserWith(t, f.sessions, func(rt *routing.Router) {
		o.BrowserRoutes(rt)
		rt.Get(pickPath, func(r *web.Request) *web.Response {
			did, stop := o.signin.Require(r)
			if stop != nil {
				return stop
			}
			return web.Text(did.String())
		})
		rt.Get(storePath, func(r *web.Request) *web.Response {
			r.Session().Put("accounts", f.storedAccounts)
			return web.Text("ok")
		})
		rt.Get(probePath, func(r *web.Request) *web.Response {
			id := signin.Browser(r)
			f.browser, f.signedIn = id, didsOf(o.signin.Accounts(r))
			f.isSignedIn = map[syntax.DID]bool{}
			for _, did := range []syntax.DID{didA, didB} {
				f.isSignedIn[did] = o.signin.IsSignedIn(r, did)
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

// Whoever is signed in when pear is deployed stays signed in, so the session's
// key and JSON are fixed.
func TestAccountsReadTodaysSession(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.storedAccounts = json.RawMessage(fmt.Sprintf(
		`[{"did":"did:plc:alice","expiresAt":%q}]`, f.now.Add(time.Hour).Format(time.RFC3339),
	))

	require.Equal(t, http.StatusOK, b.get(storePath).status)

	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

func TestSignInSetsSessionAndRegenerates(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)

	started, callbackURL := f.startSignIn(t, b, didA)
	before := cookieNamed(t, started, webui.SessionCookie)
	callback := b.step(callbackURL)
	require.Equal(t, http.StatusSeeOther, callback.status, callback.body)

	require.NotEqual(t, before, cookieNamed(t, callback, webui.SessionCookie))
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
	planted.client.SetCookie(webui.SessionCookie, cookieNamed(t, started, webui.SessionCookie))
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
	sessionID := cookieNamed(t, b.step(callbackURL), webui.SessionCookie)
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
	browser := f.browser

	// What the session's 30-minute TTL would do.
	require.NoError(t, f.sessions.Delete(t.Context(), sessionID))

	require.Empty(t, f.probe(t, b))
	require.NotEqual(t, browser, f.browser)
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

// redirectOf requires res to be a 303 and returns where it leads.
func redirectOf(t *testing.T, res landing) *url.URL {
	t.Helper()
	require.Equal(t, http.StatusSeeOther, res.status, res.body)
	loc, err := url.Parse(res.header.Get("Location"))
	require.NoError(t, err)
	return loc
}

// finishSignIn submits the sign-in page's form and follows the provider back
// to the callback, returning the callback's answer.
func (f *sessionFixture) finishSignIn(
	t *testing.T, b *testBrowser, returnPath, handle string,
) landing {
	t.Helper()
	toProvider := b.inertiaPost(signin.PagePath, url.Values{
		"return": {returnPath}, "handle": {handle},
	})
	require.Equal(t, http.StatusConflict, toProvider.status, toProvider.body)
	toCallback := b.step(toProvider.header.Get("X-Inertia-Location"))
	require.Equal(t, http.StatusSeeOther, toCallback.status, toCallback.body)
	return b.step(toCallback.header.Get("Location"))
}

// hintCookie returns the login-hint cookie res set, or nil.
func hintCookie(res landing) *http.Cookie {
	for _, c := range res.cookies {
		if c.Name == signin.LoginHintCookieName {
			return c
		}
	}
	return nil
}

func TestSessionSignInRoundTrip(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	const returnPath = probePath + "?x=1"

	b.visit(signin.PageURL(returnPath, "")).
		AssertInertia("session/sign-in").
		AssertProp("return", returnPath).
		AssertProp("loginHint", "")

	callback := f.finishSignIn(t, b, returnPath, " @"+handleA.String())
	loc := redirectOf(t, callback)
	require.Equal(t, probePath, loc.Path)
	require.Equal(t, url.Values{"x": {"1"}, "login_hint": {didA.String()}}, loc.Query())
	require.NotNil(t, hintCookie(callback))
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

func TestPickAccount(t *testing.T) {
	const (
		toSignIn = "sign-in"
		toChoose = "choose"
	)
	for _, tc := range []struct {
		name     string
		signedIn []syntax.DID
		hint     string
		want     string // a DID, toSignIn or toChoose
	}{
		{name: "nobody", want: toSignIn},
		{name: "nobody with hint", hint: handleA.String(), want: toSignIn},
		{name: "one, no hint", signedIn: []syntax.DID{didA}, want: didA.String()},
		{name: "one, hint DID", signedIn: []syntax.DID{didA}, hint: didA.String(), want: didA.String()},
		{name: "one, hint handle", signedIn: []syntax.DID{didA}, hint: handleA.String(), want: didA.String()},
		{name: "one, unresolvable hint", signedIn: []syntax.DID{didA}, hint: "nobody.example.com", want: didA.String()},
		{name: "one, hint not signed in", signedIn: []syntax.DID{didA}, hint: didC.String(), want: toSignIn},
		{name: "two, hint B", signedIn: []syntax.DID{didA, didB}, hint: didB.String(), want: didB.String()},
		{name: "two, no hint", signedIn: []syntax.DID{didA, didB}, want: toChoose},
		{name: "two, unresolvable hint", signedIn: []syntax.DID{didA, didB}, hint: "nobody.example.com", want: toChoose},
		{name: "two, hint not signed in", signedIn: []syntax.DID{didA, didB}, hint: didC.String(), want: toSignIn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSessionFixture(t)
			b := newTestBrowser(t, f.srv)
			for _, did := range tc.signedIn {
				f.signInAs(t, b, did)
				f.now = f.now.Add(time.Minute)
			}
			page := pickPath + "?x=1"
			if tc.hint != "" {
				page += "&login_hint=" + url.QueryEscape(tc.hint)
			}

			res := b.step(page)

			switch tc.want {
			case toSignIn:
				loc := redirectOf(t, res)
				require.Equal(t, signin.PagePath, loc.Path)
				require.Equal(t, page, loc.Query().Get("return"))
				require.Equal(t, tc.hint, loc.Query().Get("login_hint"))
			case toChoose:
				loc := redirectOf(t, res)
				require.Equal(t, signin.ChoosePath, loc.Path)
				require.Equal(t, page, loc.Query().Get("return"))
			default:
				require.Equal(t, http.StatusOK, res.status, res.body)
				require.Equal(t, tc.want, res.body)
			}
		})
	}
}

// Sign-in for a hinted person who isn't signed in comes back acting as them,
// beside whoever already was.
func TestPickAccountSignsInTheHinted(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)
	f.now = f.now.Add(time.Minute)

	signIn := redirectOf(t, b.step(pickPath+"?login_hint="+url.QueryEscape(didC.String())))
	b.visit(signIn.String()).AssertProp("loginHint", didC.String())
	callback := f.finishSignIn(t, b, signIn.Query().Get("return"), didC.String())

	picked := b.get(redirectOf(t, callback).String())
	require.Equal(t, http.StatusOK, picked.status, picked.body)
	require.Equal(t, didC.String(), picked.body)
	require.Equal(t, []syntax.DID{didC, didA}, f.probe(t, b))
}

func TestChoosePage(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	const returnPath = pickPath + "?x=1"
	choose := signin.ChoosePath + "?" + url.Values{"return": {returnPath}}.Encode()

	empty := redirectOf(t, b.step(choose))
	require.Equal(t, signin.PageURL(returnPath, ""), empty.String())

	f.signInAs(t, b, didA)
	f.now = f.now.Add(time.Minute)
	f.signInAs(t, b, didB)

	b.visit(choose).
		AssertInertia("session/choose").
		AssertProp("accounts", []chooserAccount{
			{DID: didB, Handle: handleB.String(), Href: signin.WithLoginHint(returnPath, didB)},
			{DID: didA, Handle: handleA.String(), Href: signin.WithLoginHint(returnPath, didA)},
		}).
		AssertProp("another", signin.PageURL(returnPath, ""))

	b.visit(signin.ChoosePath+"?return=%2F%2Fevil.example").
		AssertProp("another", signin.PageURL("/", "")).
		AssertProp("accounts", []chooserAccount{
			{DID: didB, Handle: handleB.String(), Href: signin.WithLoginHint("/", didB)},
			{DID: didA, Handle: handleA.String(), Href: signin.WithLoginHint("/", didA)},
		})
}

func TestSessionSignInPrefillsFromHintCookie(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)

	b.visit(signin.PageURL("/", "")).AssertProp("loginHint", handleA.String())
	b.visit(signin.PageURL("/", handleB.String())).AssertProp("loginHint", handleB.String())
}

func TestSessionSignInRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ handle, want string }{
		"a group":           {testGroup.String(), "Sign in as a person, not an organization."},
		"an unknown handle": {"nobody.example.com", "We couldn't find that account."},
		"nothing":           {"", "We couldn't find that account."},
		"not an identifier": {"???", "We couldn't find that account."},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSessionFixture(t)
			b := newTestBrowser(t, f.srv)
			page := signin.PageURL("/", "")
			b.visit(page)

			res := b.inertiaPost(signin.PagePath, url.Values{
				"return": {"/"}, "handle": {tc.handle},
			})

			// Back to the form, not on to a provider, which is where a hop
			// would have been saved.
			require.Equal(t, http.StatusFound, res.status, res.body)
			require.Empty(t, res.header.Get("X-Inertia-Location"))
			b.visit(res.header.Get("Location")).
				AssertInertia("session/sign-in").
				AssertProp("errors", map[string]string{"handle": tc.want})
		})
	}
}

// formTab is a page open in a tab of a browser.
type formTab struct {
	b *testBrowser
	// referer is what a browser sends from the page to pear, under the page's
	// Referrer-Policy.
	referer string
}

// asInertia makes req the request Inertia's XHR sends.
func asInertia(req *http.Request) {
	req.Header.Set("X-Inertia", "true")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Accept", "text/html, application/xhtml+xml")
}

// openTab loads u as a browser does: by an Inertia visit, or as a full page
// load, which the session remembers as the previous page.
func openTab(b *testBrowser, u string, inertiaVisit bool) formTab {
	b.t.Helper()
	req := b.newRequest(http.MethodGet, u, nil)
	if inertiaVisit {
		asInertia(req)
	}
	res := b.do(req, false)
	require.Equal(b.t, http.StatusOK, res.status, res.body)
	tab := formTab{b: b}
	if res.header.Get("Referrer-Policy") != "no-referrer" {
		tab.referer = b.abs(u)
	}
	return tab
}

// submitSignIn posts the tab's sign-in form, without following the answer.
func (tab formTab) submitSignIn(returnPath, handle string) landing {
	tab.b.t.Helper()
	req := tab.b.newRequest(http.MethodPost, signin.PagePath, url.Values{
		"return": {returnPath}, "handle": {handle},
	})
	asInertia(req)
	if tab.referer != "" {
		req.Header.Set("Referer", tab.referer)
	}
	return tab.b.do(req, false)
}

// requireSignInRefused checks res went back to the sign-in form that returns
// to returnPath, showing that handle wasn't found and keeping what was typed.
func requireSignInRefused(b *testBrowser, res landing, returnPath, handle string) {
	b.t.Helper()
	require.Equal(b.t, http.StatusFound, res.status, res.body)
	b.visit(res.header.Get("Location")).
		AssertInertia("session/sign-in").
		AssertProp("return", returnPath).
		AssertProp("loginHint", handle).
		AssertProp("errors", map[string]string{"handle": "We couldn't find that account."})
}

const unknownHandle = "nobody.example.com"

// Signing out from a page lands on sign-in by an Inertia visit, which the
// session doesn't remember, so only the Referer says where the form is.
func TestSessionSignInErrorAfterSigningOut(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)
	page := pickPath
	require.Equal(t, http.StatusSeeOther, signOut(b, page, didA).status)
	signIn := redirectOf(t, inertiaGet(b, page))
	require.Equal(t, signin.PagePath, signIn.Path)

	res := openTab(b, signIn.RequestURI(), true).submitSignIn(page, unknownHandle)

	requireSignInRefused(b, res, page, unknownHandle)
}

// The session remembers the last page loaded, which is the other tab's.
func TestSessionSignInErrorStaysInItsTab(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	first := openTab(b, signin.PageURL("/ui/first", ""), false)
	openTab(b, signin.PageURL("/ui/second", ""), false)

	res := first.submitSignIn("/ui/first", unknownHandle)

	requireSignInRefused(b, res, "/ui/first", unknownHandle)
}

// Privacy extensions strip the Referer, so the form's URL is named.
func TestSessionSignInErrorWithoutReferer(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	first := openTab(b, signin.PageURL("/ui/first", ""), false)
	openTab(b, signin.PageURL("/ui/second", ""), false)
	first.referer = ""

	res := first.submitSignIn("/ui/first", unknownHandle)

	requireSignInRefused(b, res, "/ui/first", unknownHandle)
}

func TestSessionSignInBadReturn(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)

	callback := f.finishSignIn(t, b, "//evil.example", handleA.String())

	loc := redirectOf(t, callback)
	require.Empty(t, loc.Host)
	require.Equal(t, "/", loc.Path)
}

// signOut submits the sign-out form without following its redirect.
func signOut(b *testBrowser, returnPath string, did syntax.DID) landing {
	b.t.Helper()
	return b.do(b.newRequest(http.MethodPost, signin.SignOutPath, url.Values{
		"return": {returnPath}, "did": {did.String()},
	}), false)
}

// requireSignedOut checks res ended every sign-in of the browser that was
// browser with session cookie session.
func (f *sessionFixture) requireSignedOut(
	t *testing.T, b *testBrowser, res landing, browser signin.BrowserID, session string,
) {
	t.Helper()
	require.NotEqual(t, session, cookieNamed(t, res, webui.SessionCookie))
	hint := hintCookie(res)
	require.NotNil(t, hint)
	require.Negative(t, hint.MaxAge)
	require.Empty(t, f.probe(t, b))
	require.NotEqual(t, browser, f.browser)
	require.ErrorIs(t, f.sessions.Get(t.Context(), session, new([]byte)), keyval.ErrNotFound)
}

func TestSessionSignOut(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)
	f.now = f.now.Add(time.Minute)
	consent := f.signInAs(t, b, didB)
	f.probe(t, b)
	browser := f.browser

	res := signOut(b, probePath, "")

	require.Equal(t, probePath, redirectOf(t, res).String())
	f.requireSignedOut(t, b, res, browser, cookieNamed(t, consent, webui.SessionCookie))
}

func TestSessionSignOutLast(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	consent := f.signInAs(t, b, didA)
	f.probe(t, b)
	browser := f.browser

	res := signOut(b, "//evil.example", didA)

	require.Equal(t, "/", redirectOf(t, res).String())
	f.requireSignedOut(t, b, res, browser, cookieNamed(t, consent, webui.SessionCookie))
}

func TestSessionSignOutOne(t *testing.T) {
	// signInBoth signs first and then second in.
	signInBoth := func(
		t *testing.T, first, second syntax.DID,
	) (*sessionFixture, *testBrowser, landing) {
		t.Helper()
		f := newSessionFixture(t)
		b := newTestBrowser(t, f.srv)
		f.signInAs(t, b, first)
		f.now = f.now.Add(time.Minute)
		consent := f.signInAs(t, b, second)
		f.probe(t, b)
		return f, b, consent
	}

	t.Run("hint cookie names another", func(t *testing.T) {
		f, b, consent := signInBoth(t, didA, didB)
		browser := f.browser

		res := signOut(b, probePath, didA)

		require.Equal(t, probePath, redirectOf(t, res).String())
		require.Nil(t, hintCookie(res))
		require.Equal(t, []syntax.DID{didB}, f.probe(t, b))
		require.Equal(t, browser, f.browser)

		done := b.post("/oauth/consent", url.Values{"request": {requestOf(t, consent.url)}})
		require.Equal(t, http.StatusOK, done.status, done.body)
		require.Len(t, f.app.callbacks, 1)
		require.NotEmpty(t, f.app.callbacks[0].Get("code"))
	})

	t.Run("hint cookie names them", func(t *testing.T) {
		f, b, _ := signInBoth(t, didB, didA)

		res := signOut(b, "/", didA)

		hint := hintCookie(res)
		require.NotNil(t, hint)
		require.Negative(t, hint.MaxAge)
		require.Equal(t, []syntax.DID{didB}, f.probe(t, b))
	})

	t.Run("nobody signed in by that DID", func(t *testing.T) {
		f, b, _ := signInBoth(t, didA, didB)
		browser := f.browser

		res := signOut(b, "/", didC)

		require.Equal(t, "/", redirectOf(t, res).String())
		require.Nil(t, hintCookie(res))
		require.Equal(t, []syntax.DID{didB, didA}, f.probe(t, b))
		require.Equal(t, browser, f.browser)
	})
}

func TestSessionSignOutNeedsCSRF(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)

	req := b.newRequest(http.MethodPost, signin.SignOutPath, url.Values{"return": {"/"}})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res := b.do(req, false)

	require.Equal(t, http.StatusForbidden, res.status, res.body)
	require.Equal(t, "token-mismatch", res.header.Get("X-Csrf-Error"))
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

// offSite are paths that look local until re-serializing them turns their %2F
// into a slash.
var offSite = []string{
	"/%2Fevil.example/é",
	`/%2Fevil.example/"`,
	"/%2Fevil.example/ ",
}

// requireOnPear checks a browser would read path as one on the same site.
func requireOnPear(t *testing.T, path string) {
	t.Helper()
	require.True(t, strings.HasPrefix(path, "/"), "%q", path)
	require.False(t, strings.HasPrefix(path, "//"), "%q", path)
	require.False(t, strings.HasPrefix(path, `/\`), "%q", path)
}

func TestReturnStaysOnPearOnceReserialized(t *testing.T) {
	for _, raw := range offSite {
		requireOnPear(t, signin.SafeReturn(raw))
		requireOnPear(t, signin.WithLoginHint(signin.SafeReturn(raw), didA))
		requireOnPear(t, signin.WithLoginHint(signin.SafeReturn(raw), ""))
		requireOnPear(t, signin.WithLoginHint(raw, didA))
	}
}

func TestChoosePageOffSiteReturn(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)

	for _, raw := range offSite {
		page := b.visit(signin.ChoosePath + "?" + url.Values{"return": {raw}}.Encode())

		accounts := page.Prop[[]chooserAccount]("accounts")
		require.Len(t, accounts, 1)
		requireOnPear(t, accounts[0].Href)
	}
}

func TestSessionSignInOffSiteReturn(t *testing.T) {
	for _, raw := range offSite {
		f := newSessionFixture(t)
		b := newTestBrowser(t, f.srv)

		callback := f.finishSignIn(t, b, raw, handleA.String())

		require.Equal(t, http.StatusSeeOther, callback.status, callback.body)
		requireOnPear(t, callback.header.Get("Location"))
	}
}

func TestSessionSignInWrongAccount(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.providerSignsIn = didB

	callback := f.finishSignIn(t, b, "/", handleA.String())

	require.Equal(t, http.StatusUnauthorized, callback.status, callback.body)
	require.Empty(t, callback.header.Get("Location"))
	require.Empty(t, f.probe(t, b))
}

// msgNotSignedIn is what consent answers when nothing proves who is approving.
const msgNotSignedIn = "complete sign-in before approving access"

// requireConsentRefused requires that b can neither see nor approve the
// request waiting at consent.
func (f *sessionFixture) requireConsentRefused(t *testing.T, b *testBrowser, consent landing) {
	t.Helper()
	requireError(b, consent.url.RequestURI(), http.StatusUnauthorized, msgNotSignedIn)
	done := b.post("/oauth/consent", url.Values{"request": {requestOf(t, consent.url)}})
	require.Equal(t, http.StatusUnauthorized, done.status, done.body)
	require.Empty(t, f.app.callbacks)
}

func TestConsentRefusedAfterSignOut(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	consent := f.signInAs(t, b, didA)
	f.now = f.now.Add(time.Minute)
	f.signInAs(t, b, didB)

	b.post(signin.SignOutPath, url.Values{"did": {didA.String()}, "return": {"/"}})
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))

	f.requireConsentRefused(t, b, consent)
}

func TestConsentRefusedAfterSignInExpires(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	start := f.now
	consent := f.signInAs(t, b, didA)
	f.now = start.Add(6 * time.Hour)
	f.signInAs(t, b, didB)

	f.now = start.Add(12*time.Hour + time.Second)
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))

	f.requireConsentRefused(t, b, consent)
}

// The session that had the person signed in does not outlive their sign-out,
// though others stay signed in.
func TestSignOutOfOneDestroysTheOldSession(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)
	_, callbackURL := f.startSignIn(t, b, didB)
	before := cookieNamed(t, b.step(callbackURL), webui.SessionCookie)

	res := signOut(b, "/", didA)

	require.NotEqual(t, before, cookieNamed(t, res, webui.SessionCookie))
	require.ErrorIs(t, f.sessions.Get(t.Context(), before, new([]byte)), keyval.ErrNotFound)
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))
}

func inertiaGet(b *testBrowser, u string) landing {
	b.t.Helper()
	req := b.newRequest(http.MethodGet, u, nil)
	req.Header.Set("X-Inertia", "true")
	return b.do(req, false)
}

// requireError requires u to show the error page with status and message.
func requireError(b *testBrowser, u string, status int, message string) {
	b.t.Helper()
	inertiaGet(b, u).res.AssertStatus(status).
		AssertInertia("Error").
		AssertProp("error.message", message)
}

// Another site's POST arrives without the session cookie, so authorize takes
// only GETs, and refusing one leaves the browser's sign-ins alone.
func TestAuthorizePostRefusedKeepsSignIns(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)

	res := newTestBrowser(t, f.srv).post("/oauth/authorize", url.Values{"client_id": {"x"}})

	require.Equal(t, http.StatusMethodNotAllowed, res.status, res.body)
	require.Empty(t, res.cookies)
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

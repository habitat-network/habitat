package authorize

import (
	"context"
	"errors"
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
	"golang.org/x/oauth2"

	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
	"github.com/habitat-network/habitat/internal/webui/webuitest"
)

const (
	didA = syntax.DID("did:plc:alice")
	didB = syntax.DID("did:plc:bob")
)

// signInStart is when the tests' first sign-in happens.
var signInStart = time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC)

// signedInLifetime is what package signin keeps to itself but a browser sees,
// written out so that a change there fails here.
const signedInLifetime = 12 * time.Hour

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

// anyoneProvider signs in whoever each flow asked for, so one browser can sign
// several people in.
type anyoneProvider struct {
	*login_testutil.PassthroughProvider
	// instead, when set, is who comes back from every sign-in.
	instead *syntax.DID
	// refusal, when set, is how every sign-in ends.
	refusal *error
	// cannotStart, when set, is how sending someone to sign in fails.
	cannotStart *error
}

func (p anyoneProvider) Authorize(
	ctx context.Context, loginHint string,
) (string, string, string, error) {
	if *p.cannotStart != nil {
		return "", "", "", *p.cannotStart
	}
	redirect, state, _, err := p.PassthroughProvider.Authorize(ctx, loginHint)
	return redirect, state, loginHint, err
}

func (p anyoneProvider) Exchange(
	_ context.Context, _ url.Values, providerStateKey string,
) (string, login.Profile, error) {
	if *p.refusal != nil {
		return "", login.Profile{}, *p.refusal
	}
	if *p.instead != "" {
		return p.instead.String(), login.Profile{}, nil
	}
	return providerStateKey, login.Profile{}, nil
}

// namedDirectory is the dummy directory with a handle per person, so a handle
// resolves to the one it belongs to.
type namedDirectory struct {
	identity.Directory
	// down, when set to true, is a directory that resolves nothing.
	down *bool
}

const (
	didC    = syntax.DID("did:plc:carol")
	handleA = syntax.Handle("alice.example.com")
	handleB = syntax.Handle("bob.example.com")
	// handleGroup is testGroup's.
	handleGroup = syntax.Handle("gardeners.example.com")
)

var testHandles = map[syntax.DID]syntax.Handle{
	didA: handleA, didB: handleB, testGroup: handleGroup,
}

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
	if *d.down {
		return nil, errors.New("directory is down")
	}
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
	now time.Time
	// providerSignsIn, when set, is who the provider says signed in, whoever
	// was asked for.
	providerSignsIn syntax.DID
	// providerErr, when set, is how the provider turns every sign-in down.
	providerErr error
	// startErr, when set, is how the provider fails to start every sign-in.
	startErr error
	// directoryDown, when set, is a directory that resolves nothing.
	directoryDown bool

	// What the probe route last saw.
	signedIn   []syntax.DID
	isSignedIn map[syntax.DID]bool
}

const (
	probePath = "/ui/probe"
	// pickPath answers with who signin.Require says a page at it acts as.
	pickPath = "/ui/pick"
)

func newSessionFixture(t *testing.T) *sessionFixture {
	t.Helper()
	return newSessionFixtureWith(t, newTestClientApp(t, "atproto"), pearSetup{
		groups: fakeGroups{member: didA},
	})
}

// newSessionFixtureWith is newSessionFixture for app, with what s chooses other
// than how people sign in and what they are called.
func newSessionFixtureWith(t *testing.T, app *testClientApp, s pearSetup) *sessionFixture {
	t.Helper()
	pds := login_testutil.NewPassthroughProvider(t)
	f := &sessionFixture{now: signInStart}
	s.logins = &login.Router{Pds: anyoneProvider{
		pds, &f.providerSignsIn, &f.providerErr, &f.startErr,
	}}
	s.directory = namedDirectory{pdsoauth.NewDummyDirectory("http://pds.url"), &f.directoryDown}
	o := newPear(t, s)
	o.now = func() time.Time { return f.now }
	browser := webuitest.New(t, keyval_testutil.New(t), func(rt *routing.Router) {
		o.authorize.Routes(rt)
		rt.Get(pickPath, func(r *web.Request) *web.Response {
			did, stop := o.signin.Require(r)
			if stop != nil {
				return stop
			}
			return web.Text(did.String())
		})
		rt.Get(probePath, func(r *web.Request) *web.Response {
			f.signedIn = didsOf(o.signin.Accounts(r))
			f.isSignedIn = map[syntax.DID]bool{}
			for _, did := range []syntax.DID{didA, didB} {
				f.isSignedIn[did] = o.signin.IsSignedIn(r, did)
			}
			return web.Text("ok")
		})
	})
	srv := serveOAuth(t, o, browser, nil)
	pds.RedirectURI = srv.URL + "/oauth-callback"
	f.browserFixture = browserFixture{o: o, srv: srv, app: app, pds: pds}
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

	done := b.post(consentPath, consentFields(b, requestOf(t, consent.url)))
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
		req := b.newRequest(http.MethodPost, consentPath, url.Values{
			"request": {requestA}, "account": {didA.String()}, "_token": {token},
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

func TestGroupSignInRecordsTheAuthorizer(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)

	landed := b.get(f.authorizeURL(f.newFlow("client-state"), testGroup))
	require.Equal(t, memberPath, landed.url.Path, landed.body)
	toPDS := b.inertiaPost(memberPath, url.Values{
		"request": {requestOf(t, landed.url)},
		"handle":  {didA.String()},
	})
	require.Equal(t, http.StatusConflict, toPDS.status, toPDS.body)
	consent := b.get(toPDS.header.Get("X-Inertia-Location"))
	require.Equal(t, consentPath, consent.url.Path, consent.body)

	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

// msgCannotStart is what a handle form shows when the provider can't start.
const msgCannotStart = "Couldn't sign in with that handle. Check it and try again."

func TestGroupSignInProviderCannotStart(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	landed := b.get(f.authorizeURL(f.newFlow("client-state"), testGroup))
	require.Equal(t, memberPath, landed.url.Path, landed.body)
	f.startErr = errors.New("provider is down")

	res := b.inertiaPost(memberPath, url.Values{
		"request": {requestOf(t, landed.url)},
		"handle":  {didA.String()},
	})

	require.Equal(t, http.StatusFound, res.status, res.body)
	b.visit(res.header.Get("Location")).
		AssertInertia("authorize/member").
		AssertProp("errors", map[string]string{"handle": msgCannotStart})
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
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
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

func TestSessionSignInRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ handle, want string }{
		"a group":           {testGroup.String(), "Sign in as a person, not an organization."},
		"an unknown handle": {"nobody.example.com", "We couldn't find that account. Check the handle and try again."},
		"nothing":           {"", "Enter your handle."},
		"not an identifier": {"???", "We couldn't find that account. Check the handle and try again."},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSessionFixture(t)
			b := newTestBrowser(t, f.srv)
			page := signin.PageURL("/", "")
			b.visit(page)

			res := b.inertiaPost(signin.PagePath, url.Values{
				"return": {"/"}, "handle": {tc.handle},
			})

			// Back to the form, not on to a provider.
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
		AssertProp("errors", map[string]string{"handle": signin.MsgAccountNotFound})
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

// requireConsentSignsIn requires that b can neither see nor approve the request
// waiting at consent, and that both send it to the login provider instead. It
// returns the provider's URL.
func (f *sessionFixture) requireConsentSignsIn(
	t *testing.T, b *testBrowser, consent landing,
) string {
	t.Helper()
	f.redirectsToProvider(t, b, consent.url.RequestURI())
	res := b.do(b.newRequest(
		http.MethodPost, consentPath, url.Values{"request": {requestOf(t, consent.url)}},
	), false)
	provider := redirectOf(t, res)
	require.Equal(t, "/authorize", provider.Path)
	require.Empty(t, f.app.callbacks)
	return provider.String()
}

// Signing out takes back what the request had. While someone else is signed in,
// signing in again carries on.
func TestSignedOutRequestSignsInAgain(t *testing.T) {
	t.Run("the only person", func(t *testing.T) {
		f := newSessionFixture(t)
		b := newTestBrowser(t, f.srv)
		consent := b.get(f.authorizeURL(f.newFlow("client-state"), didA))
		require.Equal(t, consentPath, consent.url.Path, consent.body)

		signOut(b, "/", didA)

		// The browser's ID went with its last sign-in.
		requireError(b, consent.url.String(), http.StatusBadRequest, msgRequestExpired)
	})

	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	flow := f.newFlow("client-state")
	consent := b.get(f.authorizeURL(flow, didA))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	f.signInAs(t, b, didB)
	signOut(b, "/", didA)

	provider := f.requireConsentSignsIn(t, b, consent)

	request := requestOf(t, consent.url)
	requireAtConsent(t, b, provider, request)
	code := approveRequest(t, b, request).Query().Get("code")
	token, ok, err := f.o.ValidateRaw(t.Context(), f.exchange(t, flow, code).AccessToken)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, didA, token.Subject)
}

func TestConsentRefusedAfterSignOut(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	consent := f.signInAs(t, b, didA)
	f.now = f.now.Add(time.Minute)
	f.signInAs(t, b, didB)

	b.post(signin.SignOutPath, url.Values{"did": {didA.String()}, "return": {"/"}})
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))

	f.requireConsentSignsIn(t, b, consent)
}

// Signing one person out changes the session ID, but not what the others were in
// the middle of.
func TestConsentSurvivesAnothersSignOut(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	f.signInAs(t, b, didA)
	f.now = f.now.Add(time.Minute)
	consent := f.signInAs(t, b, didB)

	res := signOut(b, probePath, didA)

	require.Equal(t, probePath, redirectOf(t, res).String())
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))

	done := b.post(consentPath, consentFields(b, requestOf(t, consent.url)))
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)
	require.NotEmpty(t, f.app.callbacks[0].Get("code"))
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

	f.requireConsentSignsIn(t, b, consent)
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

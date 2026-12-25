package signin

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/habitat-network/habitat/internal/webui"
	"github.com/habitat-network/habitat/internal/webui/webuitest"
)

const testSessionBase = "https://pear.test"

const (
	didC    = syntax.DID("did:plc:carol")
	handleA = syntax.Handle("alice.example.com")
	handleB = syntax.Handle("bob.example.com")
)

const (
	// signInPath signs in the person its did names.
	signInPath = "/ui/sign-in-as"
	probePath  = "/ui/probe"
	// pickPath answers with who Require says a page at it acts as.
	pickPath = "/ui/pick"
	// startPath starts a sign-in for did that comes back to return.
	startPath = "/ui/start"
	// completedPath notes whether attempt ended with did signed in.
	completedPath = "/ui/completed"
	// storePath stores the fixture's storedAccounts in the session.
	storePath = "/ui/store"
)

// fixture is a Service on a clock the test moves, served with test-only routes
// that sign people in and note who is.
type fixture struct {
	handler  http.Handler
	sessions keyval.Store
	now      time.Time
	// storedAccounts is what storePath puts in the session as who is signed in.
	storedAccounts json.RawMessage
	provider       *testProvider
	// organization, when set, is an organization's account.
	organization syntax.DID
	// organizationErr, when set, is how asking whose account it is fails.
	organizationErr error
	// attempts is the store sign-ins in progress are kept in.
	attempts *failingPuts

	// What the start and completed routes last saw.
	attempt   AttemptID
	startRes  *web.Response
	startErr  error
	completed bool

	// What the probe route last saw.
	browser  BrowserID
	signedIn []syntax.DID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		sessions: keyval_testutil.New(t),
		now:      signInStart,
		provider: &testProvider{},
		attempts: &failingPuts{Store: keyval_testutil.New(t), prefix: new(string)},
	}
	directory := identity.NewMockDirectory()
	directory.Insert(identity.Identity{DID: didA, Handle: handleA})
	directory.Insert(identity.Identity{DID: didB, Handle: handleB})
	s, err := New(
		&login.Router{Pds: f.provider}, directory, nil,
		func(_ context.Context, did syntax.DID) (bool, error) {
			return did == f.organization, f.organizationErr
		},
		f.attempts, noop.Meter{},
		func() time.Time { return f.now },
	)
	require.NoError(t, err)
	f.handler = webuitest.New(t, f.sessions, func(rt *routing.Router) {
		s.Routes(rt)
		rt.Get(startPath, func(r *web.Request) *web.Response {
			query := r.URL.Query()
			f.attempt, f.startRes, f.startErr = s.Start(
				r, syntax.DID(query.Get("did")), query.Get("return"),
			)
			if f.startErr != nil {
				return web.Text("not started")
			}
			return f.startRes
		})
		rt.Get(completedPath, func(r *web.Request) *web.Response {
			query := r.URL.Query()
			f.completed = s.Completed(
				r, AttemptID(query.Get("attempt")), syntax.DID(query.Get("did")),
			)
			return web.Text("ok")
		})
		// What the callback does once a login provider says who someone is.
		rt.Get(signInPath, func(r *web.Request) *web.Response {
			did := syntax.DID(r.URL.Query().Get("did"))
			s.signIn(r, did)
			return web.Text("ok")
		})
		rt.Get(pickPath, func(r *web.Request) *web.Response {
			did, stop := s.Require(r)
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
			f.browser, f.signedIn = Browser(r), didsOf(s.Accounts(r))
			return web.Text("ok")
		})
	})
	return f
}

// testProvider stands in for a PDS. It sends the browser straight back to the
// callback and signs in whoever was asked for.
type testProvider struct {
	// asked is how many sign-ins it was asked to start.
	asked int
	// instead, when set, is who comes back from every sign-in.
	instead      syntax.DID
	noState      bool
	authorizeErr error
	exchangeErr  error
	// onExchange, when set, runs while the sign-in is being exchanged.
	onExchange func()
}

func (p *testProvider) Authorize(
	_ context.Context, loginHint string,
) (string, string, string, error) {
	p.asked++
	if p.authorizeErr != nil {
		return "", "", "", p.authorizeErr
	}
	state := utils.RandomNonce(16)
	if p.noState {
		state = ""
	}
	return testSessionBase + CallbackPath + "?state=" + state, state, loginHint, nil
}

func (p *testProvider) Exchange(
	_ context.Context, _ url.Values, providerStateKey string,
) (string, login.Profile, error) {
	if p.onExchange != nil {
		p.onExchange()
	}
	if p.exchangeErr != nil {
		return "", login.Profile{}, p.exchangeErr
	}
	if p.instead != "" {
		return p.instead.String(), login.Profile{}, nil
	}
	return providerStateKey, login.Profile{}, nil
}

// failingPuts is a keyval.Store that fails to write keys starting with prefix,
// when there is one.
type failingPuts struct {
	keyval.Store
	prefix *string
}

func (s *failingPuts) Put(
	ctx context.Context, key string, value any, ttl time.Duration,
) error {
	if err := s.failure(key); err != nil {
		return err
	}
	return s.Store.Put(ctx, key, value, ttl)
}

func (s *failingPuts) PutIfPresent(
	ctx context.Context, key string, value any, ttl time.Duration,
) error {
	if err := s.failure(key); err != nil {
		return err
	}
	return s.Store.PutIfPresent(ctx, key, value, ttl)
}

// failure is what writing key fails with, if it does.
func (s *failingPuts) failure(key string) error {
	if *s.prefix != "" && strings.HasPrefix(key, *s.prefix) {
		return errors.New("store is down")
	}
	return nil
}

func (s *failingPuts) Namespace(ns string) keyval.Store {
	return &failingPuts{Store: s.Store.Namespace(ns), prefix: s.prefix}
}

// testBrowser is one browser, with its own cookies. It doesn't follow
// redirects.
type testBrowser struct {
	client *webtest.Client
}

func (f *fixture) newBrowser(t *testing.T) *testBrowser {
	t.Helper()
	return &testBrowser{client: webtest.New(t, f.handler).WithoutRedirects()}
}

// step requests path.
func (b *testBrowser) step(path string) *webtest.Response {
	return b.client.Get(testSessionBase + path)
}

// visit loads a page as an Inertia visit, to assert its props on.
func (b *testBrowser) visit(path string) *webtest.Response {
	return b.client.WithHeader("X-Inertia", "true").Get(testSessionBase + path).AssertOK()
}

// signOut submits the sign-out form.
func signOut(b *testBrowser, returnPath string, did syntax.DID) *webtest.Response {
	return b.client.Post(testSessionBase+SignOutPath, url.Values{
		"return": {returnPath}, "did": {did.String()},
	})
}

// probe returns who is signed in to b.
func (f *fixture) probe(t *testing.T, b *testBrowser) []syntax.DID {
	t.Helper()
	b.step(probePath).AssertOK()
	return f.signedIn
}

// signInAs signs did in to b.
func (f *fixture) signInAs(t *testing.T, b *testBrowser, did syntax.DID) *webtest.Response {
	t.Helper()
	return b.step(signInPath + "?did=" + url.QueryEscape(did.String())).AssertOK()
}

// cookieNamed returns the value of the cookie res set.
func cookieNamed(t *testing.T, res *webtest.Response, name string) string {
	t.Helper()
	cookie := res.Cookie(name)
	require.NotNil(t, cookie, "no cookie %s", name)
	return cookie.Value
}

// redirectOf requires res to be a 303 and returns where it leads.
func redirectOf(t *testing.T, res *webtest.Response) *url.URL {
	t.Helper()
	require.Equal(t, http.StatusSeeOther, res.Status, res.Body)
	loc, err := url.Parse(res.Header.Get("Location"))
	require.NoError(t, err)
	return loc
}

// browserIDRecorder serves routes that note the browser ID each request saw,
// without putting it in the response.
type browserIDRecorder struct {
	ui  *webuitest.Handler
	ids []BrowserID
}

func newBrowserIDRecorder(t *testing.T) *browserIDRecorder {
	t.Helper()
	rec := &browserIDRecorder{}
	// route records the browser ID and then does to the session what after does.
	route := func(after func(r *web.Request)) func(*web.Request) *web.Response {
		return func(r *web.Request) *web.Response {
			id := Browser(r)
			rec.ids = append(rec.ids, id)
			after(r)
			return web.Text("ok")
		}
	}
	rec.ui = webuitest.New(t, keyval_testutil.New(t), func(rt *routing.Router) {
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

// Whoever is signed in when pear is deployed stays signed in, so the session's
// key and JSON are fixed.
func TestAccountsReadTodaysSession(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	f.storedAccounts = json.RawMessage(fmt.Sprintf(
		`[{"did":"did:plc:alice","expiresAt":%q}]`, f.now.Add(time.Hour).Format(time.RFC3339),
	))

	require.Equal(t, http.StatusOK, b.step(storePath).Status)

	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

// Whoever planted the session ID someone signs in with doesn't get the sign-in,
// but what the browser had in progress is still its own.
func TestSignInRegeneratesSession(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	before := cookieNamed(t, b.step(probePath), webui.SessionCookie)
	browser := f.browser

	res := f.signInAs(t, b, didA)

	require.NotEqual(t, before, cookieNamed(t, res, webui.SessionCookie))
	require.ErrorIs(t, f.sessions.Get(t.Context(), before, new([]byte)), keyval.ErrNotFound)
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
	require.Equal(t, browser, f.browser)
}

func TestSignedInExpiresAfterTwelveHoursEach(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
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
	f := newFixture(t)
	b := f.newBrowser(t)
	sessionID := cookieNamed(t, f.signInAs(t, b, didA), webui.SessionCookie)
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
	browser := f.browser

	// What the session's 30-minute TTL would do.
	require.NoError(t, f.sessions.Delete(t.Context(), sessionID))

	require.Empty(t, f.probe(t, b))
	require.NotEqual(t, browser, f.browser)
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
			f := newFixture(t)
			b := f.newBrowser(t)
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
				require.Equal(t, PagePath, loc.Path)
				require.Equal(t, page, loc.Query().Get("return"))
				require.Equal(t, tc.hint, loc.Query().Get("login_hint"))
			case toChoose:
				loc := redirectOf(t, res)
				require.Equal(t, ChoosePath, loc.Path)
				require.Equal(t, page, loc.Query().Get("return"))
			default:
				require.Equal(t, http.StatusOK, res.Status, res.Body)
				require.Equal(t, tc.want, res.Body)
			}
		})
	}
}

// shownAccount is one person in the account chooser's props, written out so
// that renaming one of chooserAccount's fails here.
type shownAccount struct {
	DID    syntax.DID `json:"did"`
	Handle string     `json:"handle"`
	Href   string     `json:"href"`
}

func TestChoosePage(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	const returnPath = pickPath + "?x=1"
	choose := ChoosePath + "?" + url.Values{"return": {returnPath}}.Encode()

	empty := redirectOf(t, b.step(choose))
	require.Equal(t, PageURL(returnPath, ""), empty.String())

	f.signInAs(t, b, didA)
	f.now = f.now.Add(time.Minute)
	f.signInAs(t, b, didB)

	b.visit(choose).
		AssertInertia("session/choose").
		AssertProp("accounts", []shownAccount{
			{DID: didB, Handle: handleB.String(), Href: WithLoginHint(returnPath, didB)},
			{DID: didA, Handle: handleA.String(), Href: WithLoginHint(returnPath, didA)},
		}).
		AssertProp("another", PageURL(returnPath, ""))

	b.visit(ChoosePath+"?return=%2F%2Fevil.example").
		AssertProp("another", PageURL("/", "")).
		AssertProp("accounts", []shownAccount{
			{DID: didB, Handle: handleB.String(), Href: WithLoginHint("/", didB)},
			{DID: didA, Handle: handleA.String(), Href: WithLoginHint("/", didA)},
		})
}

func TestSessionSignInPrefillsFromHint(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	f.signInAs(t, b, didA)

	b.visit(PageURL("/", "")).AssertProp("loginHint", "")
	b.visit(PageURL("/", handleB.String())).AssertProp("loginHint", handleB.String())
}

// A provider that can't start sends the form back rather than failing.
func TestSessionSignInProviderCannotStart(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	f.provider.authorizeErr = errors.New("provider is down")
	const returnPath = pickPath + "?x=1"

	res := b.client.WithHeader("X-Inertia", "true").Post(
		testSessionBase+PagePath,
		url.Values{"return": {returnPath}, "handle": {" @" + handleA.String()}},
	)

	require.Equal(t, http.StatusFound, res.Status, res.Body)
	require.Empty(t, res.Header.Get("X-Inertia-Location"))
	b.visit(res.Header.Get("Location")).
		AssertInertia("session/sign-in").
		AssertProp("return", returnPath).
		AssertProp("loginHint", handleA.String()).
		AssertProp("errors", map[string]string{"handle": msgCannotStart})
}

// requireSignedOut checks res ended every sign-in of the browser that was
// browser with session cookie session.
func (f *fixture) requireSignedOut(
	t *testing.T, b *testBrowser, res *webtest.Response, browser BrowserID, session string,
) {
	t.Helper()
	require.NotEqual(t, session, cookieNamed(t, res, webui.SessionCookie))
	require.Empty(t, f.probe(t, b))
	require.NotEqual(t, browser, f.browser)
	require.ErrorIs(t, f.sessions.Get(t.Context(), session, new([]byte)), keyval.ErrNotFound)
}

func TestSessionSignOut(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	f.signInAs(t, b, didA)
	f.now = f.now.Add(time.Minute)
	signedIn := f.signInAs(t, b, didB)
	f.probe(t, b)
	browser := f.browser

	res := signOut(b, probePath, "")

	require.Equal(t, probePath, redirectOf(t, res).String())
	f.requireSignedOut(t, b, res, browser, cookieNamed(t, signedIn, webui.SessionCookie))
}

func TestSessionSignOutLast(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	signedIn := f.signInAs(t, b, didA)
	f.probe(t, b)
	browser := f.browser

	res := signOut(b, "//evil.example", didA)

	require.Equal(t, "/", redirectOf(t, res).String())
	f.requireSignedOut(t, b, res, browser, cookieNamed(t, signedIn, webui.SessionCookie))
}

func TestSessionSignOutOne(t *testing.T) {
	// signInBoth signs first and then second in.
	signInBoth := func(
		t *testing.T, first, second syntax.DID,
	) (*fixture, *testBrowser) {
		t.Helper()
		f := newFixture(t)
		b := f.newBrowser(t)
		f.signInAs(t, b, first)
		f.now = f.now.Add(time.Minute)
		f.signInAs(t, b, second)
		f.probe(t, b)
		return f, b
	}

	t.Run("the oldest", func(t *testing.T) {
		f, b := signInBoth(t, didA, didB)
		browser := f.browser

		res := signOut(b, probePath, didA)

		require.Equal(t, probePath, redirectOf(t, res).String())
		require.Equal(t, []syntax.DID{didB}, f.probe(t, b))
		require.Equal(t, browser, f.browser)
	})

	t.Run("the newest", func(t *testing.T) {
		f, b := signInBoth(t, didB, didA)

		signOut(b, "/", didA)

		require.Equal(t, []syntax.DID{didB}, f.probe(t, b))
	})

	t.Run("nobody signed in by that DID", func(t *testing.T) {
		f, b := signInBoth(t, didA, didB)
		browser := f.browser

		res := signOut(b, "/", didC)

		require.Equal(t, "/", redirectOf(t, res).String())
		require.Equal(t, []syntax.DID{didB, didA}, f.probe(t, b))
		require.Equal(t, browser, f.browser)
	})
}

func TestSessionSignOutNeedsCSRF(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	f.signInAs(t, b, didA)

	res := b.client.WithHeader("Sec-Fetch-Site", "cross-site").
		Post(testSessionBase+SignOutPath, url.Values{"return": {"/"}})

	require.Equal(t, http.StatusForbidden, res.Status, res.Body)
	require.Equal(t, "token-mismatch", res.Header.Get("X-Csrf-Error"))
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

func TestChoosePageOffSiteReturn(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	f.signInAs(t, b, didA)

	for _, raw := range offSite {
		page := b.visit(ChoosePath + "?" + url.Values{"return": {raw}}.Encode())

		accounts := page.Prop[[]shownAccount]("accounts")
		require.Len(t, accounts, 1)
		requireOnPear(t, accounts[0].Href)
	}
}

// The session that had the person signed in does not outlive their sign-out,
// though others stay signed in.
func TestSignOutOfOneDestroysTheOldSession(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	f.signInAs(t, b, didA)
	before := cookieNamed(t, f.signInAs(t, b, didB), webui.SessionCookie)

	res := signOut(b, "/", didA)

	require.NotEqual(t, before, cookieNamed(t, res, webui.SessionCookie))
	require.ErrorIs(t, f.sessions.Get(t.Context(), before, new([]byte)), keyval.ErrNotFound)
	require.Equal(t, []syntax.DID{didB}, f.probe(t, b))
}

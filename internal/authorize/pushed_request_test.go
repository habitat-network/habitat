package authorize

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/webui"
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

// consentFields is what the consent page of request sends back, with nothing ticked.
func consentFields(b *testBrowser, request string) url.Values {
	b.t.Helper()
	page := b.visit(pagePath(consentPath, request))
	return url.Values{
		"request": {request},
		"account": {page.Prop[string]("account")}, "member": {page.Prop[string]("member")},
	}
}

// approveRequest approves the request and returns where the client is sent.
func approveRequest(t *testing.T, b *testBrowser, request string) *url.URL {
	t.Helper()
	res := b.inertiaPost(consentPath, consentFields(b, request))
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
		b.visit(page.url.String()).
			AssertProp("clientId", f.app.clientID()).
			AssertProp("scopes", []string{"atproto"})

		loc := approveRequest(t, b, request)
		require.Equal(t, f.app.redirectURI(), loc.Scheme+"://"+loc.Host+loc.Path)
		require.Equal(t, flow.state, loc.Query().Get("state"))
		// The code still needs the verifier of the pushed challenge.
		token := f.exchange(t, flow, loc.Query().Get("code")).AccessToken
		info, ok, err := f.o.ValidateRaw(t.Context(), token)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, testPerson, info.Subject.String())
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
	start := f.par(t, flow)
	page := b.get(start)
	approved := b.inertiaPost(consentPath, consentFields(b, requestOf(t, page.url)))
	loc, err := url.Parse(approved.header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	code := loc.Query().Get("code")
	require.NotEmpty(t, code, approved.body)
	signature := code[strings.LastIndex(code, ".")+1:]

	for _, uri := range []string{signature, "code/" + signature} {
		for name, res := range map[string]landing{
			"authorize": b.step(authorizeURL(t, start, url.Values{"request_uri": {uri}})),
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

// redirectsToProvider requires that u sends b to the login provider, and
// returns the provider's URL.
func (f browserFixture) redirectsToProvider(t *testing.T, b *testBrowser, u string) string {
	t.Helper()
	loc := redirectOf(t, b.open(u))
	require.NotEmpty(t, loc.Host, "%s stays on pear", loc)
	require.Equal(t, "/authorize", loc.Path)
	return loc.String()
}

func TestPushedRequestBelongsToItsFirstBrowser(t *testing.T) {
	f := newBrowserFixture(t)
	owner, other := newTestBrowser(t, f.srv), newTestBrowser(t, f.srv)
	flow := f.newFlow("client-state")
	start := f.par(t, flow)
	provider := f.redirectsToProvider(t, owner, start)

	other.step(start)
	requireError(other, start, http.StatusBadRequest, msgRequestExpired)

	consent := owner.get(provider)
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	code := approveRequest(t, owner, requestOf(t, consent.url)).Query().Get("code")
	require.NotEmpty(t, f.exchange(t, flow, code).AccessToken)
}

func TestReloadingAPushedRequestCarriesOn(t *testing.T) {
	t.Run("after sign-in", func(t *testing.T) {
		f := newBrowserFixture(t)
		b := newTestBrowser(t, f.srv)
		start := f.par(t, f.newFlow("client-state"))
		consent := b.get(start)
		require.Equal(t, consentPath, consent.url.Path, consent.body)

		again := redirectOf(t, b.step(start))

		require.Equal(t, pagePath(consentPath, requestOf(t, consent.url)), again.String())
	})

	// setup returns a browser that has been to pear, since one that hasn't gets
	// a session, and so a request, per load.
	setup := func(t *testing.T) (browserFixture, *testBrowser, *storeHook, pkceFlow, string) {
		t.Helper()
		kv, hook := newHookedStore(t)
		f := newBrowserFixtureWith(t, pearSetup{kv: kv})
		b := newTestBrowser(t, f.srv)
		b.step(f.par(t, f.newFlow("another-state")))
		flow := f.newFlow("client-state")
		return f, b, hook, flow, f.par(t, flow)
	}
	// finish requires that both loads went to sign in for the same request.
	finish := func(
		t *testing.T, f browserFixture, b *testBrowser, flow pkceFlow, start string,
		first, second landing,
	) {
		t.Helper()
		u, err := url.Parse(start)
		require.NoError(t, err)
		for _, load := range []landing{first, second} {
			provider := redirectOf(t, load)
			require.Equal(t, "/authorize", provider.Path)
			requireAtConsent(t, b, provider.String(), u.Query().Get("request_uri"))
		}
		answer := approveRequest(t, b, u.Query().Get("request_uri")).Query()
		require.NotEmpty(t, f.exchange(t, flow, answer.Get("code")).AccessToken)
	}

	// The first load is held for longer than a second, as slow lookups would.
	t.Run("two at once, the second waits for the first", func(t *testing.T) {
		f, b, hook, flow, start := setup(t)
		second, looked := make(chan landing, 1), make(chan struct{}, 100)
		var held atomic.Bool
		hook.before = func(op, namespace string) {
			switch {
			case namespace != interactionNamespace:
			case op == "PutIfAbsent" && held.CompareAndSwap(false, true):
				go func() { second <- b.step(start) }()
				for looks := time.Duration(0); looks*pollInterval <= 3*time.Second/2; looks++ {
					receive(t, looked)
				}
			case op == "Get" && held.Load():
				looked <- struct{}{}
			}
		}

		first := b.step(start)

		finish(t, f, b, flow, start, first, receive(t, second))
	})

	t.Run("another load opens it just before the claim", func(t *testing.T) {
		f, b, hook, flow, start := setup(t)
		var second landing
		hook.once("PutIfAbsent", openingClaimNamespace, func() { second = b.step(start) })

		first := b.step(start)

		finish(t, f, b, flow, start, first, second)
	})

	t.Run("both open it, since the first one's claim ran out", func(t *testing.T) {
		f, b, hook, flow, start := setup(t)
		u, err := url.Parse(start)
		require.NoError(t, err)
		claims := hook.store.Namespace(openingClaimNamespace)
		var second landing
		hook.once("Delete", "", func() {
			require.NoError(t, claims.Delete(t.Context(), u.Query().Get("request_uri")))
			second = b.step(start)
		})

		first := b.step(start)

		finish(t, f, b, flow, start, first, second)
	})

	t.Run("a load whose wait came to nothing opens it", func(t *testing.T) {
		f, b, hook, flow, start := setup(t)
		u, err := url.Parse(start)
		require.NoError(t, err)
		openings := f.o.authorize.interactions.openings
		id := u.Query().Get("request_uri")
		held, err := openings.take(t.Context(), id)
		require.NoError(t, err)
		hook.once("Get", openingClaimNamespace, func() { held.release(t.Context()) })

		finish(t, f, b, flow, start, b.step(start), b.step(start))
	})

	t.Run("after the tab closed while it was opened", func(t *testing.T) {
		f, b, hook, flow, start := setup(t)
		ctx, closeTab := context.WithCancel(t.Context())
		defer closeTab()
		hook.after = func(namespace string) {
			if namespace == "" { // fosite's, so the pushed request is gone
				closeTab()
			}
		}

		b.do(b.newRequest(http.MethodGet, start, nil).WithContext(ctx), false)

		require.Error(t, ctx.Err())
		finish(t, f, b, flow, start, b.step(start), b.step(start))
	})
}

// Of two browsers that open a request at once, the first gets it.
func TestTwoBrowsersOpenAPushedRequest(t *testing.T) {
	kv, hook := newHookedStore(t)
	f := newBrowserFixtureWith(t, pearSetup{kv: kv})
	owner, other := newTestBrowser(t, f.srv), newTestBrowser(t, f.srv)
	start := f.par(t, f.newFlow("client-state"))
	second, looked := make(chan landing, 1), make(chan struct{}, 100)
	var held atomic.Bool
	hook.before = func(op, namespace string) {
		switch {
		case namespace != interactionNamespace:
		case op == "PutIfAbsent" && held.CompareAndSwap(false, true):
			go func() { second <- other.open(start) }()
			// Once to begin with, and once while it waits.
			receive(t, looked)
			receive(t, looked)
		case op == "Get" && held.Load():
			looked <- struct{}{}
		}
	}

	provider := redirectOf(t, owner.open(start))

	refused := receive(t, second)
	require.Equal(t, http.StatusBadRequest, refused.status, refused.body)
	require.Contains(t, refused.body, msgRequestExpired)
	require.Equal(t, consentPath, owner.get(provider.String()).url.Path)
}

// A request that can't be opened isn't waited for.
func TestExpiredRequestAnswersAtOnce(t *testing.T) {
	for name, before := range map[string]func(t *testing.T, f browserFixture, start string){
		"it expired": func(t *testing.T, f browserFixture, start string) {
			f.redirectsToProvider(t, newTestBrowser(t, f.srv), start)
			u, err := url.Parse(start)
			require.NoError(t, err)
			id := u.Query().Get("request_uri")
			require.NoError(t, f.o.authorize.interactions.kv.Delete(t.Context(), id))
		},
		"another browser opened it": func(t *testing.T, f browserFixture, start string) {
			f.redirectsToProvider(t, newTestBrowser(t, f.srv), start)
		},
		"opening it failed": func(t *testing.T, f browserFixture, start string) {
			res := newTestBrowser(t, f.srv).open(authorizeURL(t, start, url.Values{
				"client_id": {"https://another.example/client-metadata.json"},
			}))
			require.Contains(t, res.body, msgClientMismatch)
		},
	} {
		t.Run(name, func(t *testing.T) {
			kv, hook := newHookedStore(t)
			f := newBrowserFixtureWith(t, pearSetup{kv: kv})
			start := f.par(t, f.newFlow("client-state"))
			before(t, f, start)
			looks := 0
			hook.before = func(op, namespace string) {
				if op == "Get" && namespace == interactionNamespace {
					looks++
				}
			}

			res := newTestBrowser(t, f.srv).open(start)

			require.Equal(t, http.StatusBadRequest, res.status, res.body)
			require.Contains(t, res.body, msgRequestExpired)
			// Once to begin with, and once when nothing else is opening it.
			require.Equal(t, 2, looks)
		})
	}
}

// Opening ends before another load may open the request too.
func TestOpeningEndsBeforeItsClaim(t *testing.T) {
	directory := &deadlineDirectory{Directory: pdsoauth.NewDummyDirectory("http://pds.url")}
	f := newBrowserFixtureWith(t, pearSetup{directory: directory})
	start := f.par(t, f.newFlow("client-state"))
	began := time.Now()

	redirectOf(t, newTestBrowser(t, f.srv).open(start))

	require.NotZero(t, directory.first)
	require.Less(t, directory.first.Sub(began), openingClaimTTL)
}

// deadlineDirectory keeps the deadline of the first lookup that has one.
type deadlineDirectory struct {
	identity.Directory
	first time.Time
}

func (d *deadlineDirectory) LookupDID(
	ctx context.Context, did syntax.DID,
) (*identity.Identity, error) {
	d.see(ctx)
	return d.Directory.LookupDID(ctx, did)
}

func (d *deadlineDirectory) Lookup(
	ctx context.Context, atid syntax.AtIdentifier,
) (*identity.Identity, error) {
	d.see(ctx)
	return d.Directory.Lookup(ctx, atid)
}

func (d *deadlineDirectory) see(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok && d.first.IsZero() {
		d.first = deadline
	}
}

// A browser that has no session yet gets its cookie before the request is its.
func TestNewBrowserOpensAPushedRequest(t *testing.T) {
	setup := func(t *testing.T) (browserFixture, string) {
		t.Helper()
		f := newBrowserFixture(t)
		return f, f.par(t, f.newFlow("client-state"))
	}

	t.Run("whose first load was dropped", func(t *testing.T) {
		f, start := setup(t)
		newTestBrowser(t, f.srv).step(start) // nobody gets this answer

		consent := newTestBrowser(t, f.srv).get(start)

		require.Equal(t, consentPath, consent.url.Path, consent.body)
	})

	t.Run("that loads it twice at once", func(t *testing.T) {
		f, start := setup(t)
		// Neither load brings a cookie, and the browser keeps the later one.
		first := newTestBrowser(t, f.srv).step(start)
		second := newTestBrowser(t, f.srv).step(start)
		b := newTestBrowser(t, f.srv)
		b.client.SetCookie(webui.SessionCookie, cookieNamed(t, second, webui.SessionCookie))

		var ends []string
		for _, load := range []landing{first, second} {
			ends = append(ends, f.redirectsToProvider(t, b, redirectOf(t, load).String()))
		}

		u, err := url.Parse(start)
		require.NoError(t, err)
		requireAtConsent(t, b, ends[1], u.Query().Get("request_uri"))
	})

	t.Run("that refuses cookies", func(t *testing.T) {
		f, start := setup(t)
		again := redirectOf(t, newTestBrowser(t, f.srv).step(start))

		b := newTestBrowser(t, f.srv)
		res := b.step(again.String())

		require.Equal(t, http.StatusBadRequest, res.status, res.body)
		require.Contains(t, res.body, msgNeedsCookies)
		// From here on b keeps them, as if the person had allowed them.
		consent := b.get(again.String())
		require.Equal(t, consentPath, consent.url.Path, consent.body)
	})

	t.Run("not one that has a session", func(t *testing.T) {
		f, start := setup(t)
		b := newTestBrowser(t, f.srv)
		b.step(pagePath(resumePath, "unknown")) // which gives it one

		for _, extra := range []url.Values{nil, {cookieCheck: {"1"}}} {
			provider := redirectOf(t, b.step(authorizeURL(t, start, extra)))
			require.Equal(t, "/authorize", provider.Path, provider)
		}
	})
}

// Only what pear can have handed out is looked at.
func TestMalformedRequestURIIsExpired(t *testing.T) {
	kv, hook := newHookedStore(t)
	f := newBrowserFixtureWith(t, pearSetup{kv: kv})
	start := f.par(t, f.newFlow("client-state"))
	const prefix = "urn:ietf:params:oauth:request_uri:"
	hook.before = func(op, namespace string) { t.Errorf("%s in %q", op, namespace) }
	for _, uri := range []string{
		"unknown", prefix, prefix + "unknown", prefix + strings.Repeat("a", 42) + "\x00",
		prefix + strings.Repeat("a", 42) + "\n", prefix + strings.Repeat("a", 300),
		prefix + strings.Repeat("\xff", 43),
	} {
		malformed := authorizeURL(t, start, url.Values{"request_uri": {uri}})
		res := newTestBrowser(t, f.srv).get(malformed)
		require.Equal(t, http.StatusBadRequest, res.status, "%q: %s", uri, res.body)
		require.Contains(t, res.body, msgRequestExpired, "%q", uri)
	}
}

// The load that holds the claim may be on a server that stopped.
func TestAbandonedOpeningIsTakenOver(t *testing.T) {
	f := newBrowserFixture(t)
	openings := &f.o.authorize.interactions.openings
	openings.ttl = time.Second
	start := f.par(t, f.newFlow("client-state"))
	u, err := url.Parse(start)
	require.NoError(t, err)
	b := newTestBrowser(t, f.srv)
	b.step(pagePath(resumePath, "unknown")) // for its cookie
	_, err = openings.take(t.Context(), u.Query().Get("request_uri"))
	require.NoError(t, err)

	require.Equal(t, consentPath, b.get(start).url.Path)
	require.Greater(t, openings.wait(), openings.ttl)
}

// Until a pushed request is opened, an app that can't be reached doesn't end it.
func TestUnreachableAppKeepsItsPushedRequest(t *testing.T) {
	f := newBrowserFixture(t)
	f.app.uncached = true
	start := f.par(t, f.newFlow("client-state"))
	b := newTestBrowser(t, f.srv)

	b.step(pagePath(resumePath, "unknown")) // for its cookie

	f.app.down = true
	requireError(b, start, http.StatusBadRequest, msgClientUnavailable)

	f.app.down = false
	require.Equal(t, consentPath, b.get(start).url.Path)
}

func TestAuthorizeWithRequestURINeedsClientID(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	start := f.par(t, f.newFlow("client-state"))

	res := b.step(authorizeURL(t, start, url.Values{"client_id": nil}))

	require.Equal(t, http.StatusBadRequest, res.status, res.body)
	require.Contains(t, res.body, msgClientMissing)
	page := b.get(start)
	require.Equal(t, consentPath, page.url.Path, "the pushed request is still there")
}

func TestAuthorizeRefusesAnotherAppsClientID(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	another := url.Values{"client_id": {"https://another.example/client-metadata.json"}}

	start := f.par(t, f.newFlow("client-state"))
	b.step(start) // for its cookie
	requireError(b, authorizeURL(t, start, another), http.StatusBadRequest, msgClientMismatch)

	start = f.par(t, f.newFlow("client-state"))
	require.Equal(t, consentPath, b.get(start).url.Path)
	requireError(b, authorizeURL(t, start, another), http.StatusBadRequest, msgClientMismatch)
}

// What the app said about who is signing in is kept until a page can use it.
func TestPushedRequestKeepsItsHints(t *testing.T) {
	t.Run("one that names no account starts the account page", func(t *testing.T) {
		f := newSessionFixture(t)
		b := newTestBrowser(t, f.srv)
		hint := "@" + handleB.String()
		page := b.get(f.parWith(t, f.newFlow("client-state"), url.Values{"login_hint": {hint}}))
		require.Equal(t, accountPath, page.url.Path, page.body)
		b.visit(page.url.String()).AssertProp("loginHint", hint)
	})

	t.Run("the URL's handle isn't one", func(t *testing.T) {
		f := newSessionFixture(t)
		b := newTestBrowser(t, f.srv)
		start := f.parWith(t, f.newFlow("client-state"), noHint)
		page := b.get(authorizeURL(t, start, url.Values{"handle": {handleB.String()}}))
		require.Equal(t, accountPath, page.url.Path, page.body)
		b.visit(page.url.String()).AssertProp("loginHint", "")
	})

	t.Run("one that no longer names an account does too", func(t *testing.T) {
		f := newSessionFixture(t)
		b := newTestBrowser(t, f.srv)
		start := f.parWith(t, f.newFlow("client-state"), url.Values{
			"login_hint": {handleB.String()},
		})
		f.directoryDown = true
		page := b.get(start)
		require.Equal(t, accountPath, page.url.Path, page.body)
		b.visit(page.url.String()).AssertProp("loginHint", handleB.String())
	})

	t.Run("one beside it is the member of the group typed later", func(t *testing.T) {
		f := newSessionFixture(t)
		f.o.authorize.groups = anyMember{}
		b := newTestBrowser(t, f.srv)
		start := f.parWith(t, f.newFlow("client-state"), noHint)
		page := b.get(authorizeURL(t, start, url.Values{"login_hint": {didA.String()}}))
		require.Equal(t, accountPath, page.url.Path, page.body)
		request := requestOf(t, page.url)

		member := redirectOf(t, submitAccount(b, request, handleGroup.String()))

		require.Equal(t, memberPath, member.Path)
		b.visit(member.String()).
			AssertProp("redirectTarget", "127.0.0.1").
			AssertProp("member", handleA.String()).
			AssertProp("memberFixed", true)
		res := b.inertiaPost(memberPath, url.Values{"request": {request}})
		requireAtConsent(t, b, res.header.Get("X-Inertia-Location"), request)
		require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
	})

	t.Run("one that names the group itself names no member", func(t *testing.T) {
		f := newSessionFixture(t)
		b := newTestBrowser(t, f.srv)
		start := f.parWith(t, f.newFlow("client-state"), noHint)
		page := b.get(authorizeURL(t, start, url.Values{"login_hint": {testGroup.String()}}))
		request := requestOf(t, page.url)
		member := redirectOf(t, submitAccount(b, request, handleGroup.String()))
		b.visit(member.String()).AssertProp("member", "").AssertProp("memberFixed", false)
	})
}

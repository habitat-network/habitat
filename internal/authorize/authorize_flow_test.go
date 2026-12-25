package authorize

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/metric"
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
	done := b.post(consentPath, url.Values{"request": {requestOf(t, consent.url)}})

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

	second.redirectsToProvider(t, b, pagePath(consentPath, requestB))
	refused := b.do(
		b.newRequest(http.MethodPost, consentPath, url.Values{"request": {requestB}}), false,
	)
	require.Equal(t, "/authorize", redirectOf(t, refused).Path)
	require.Empty(t, second.app.callbacks)

	done := b.post(consentPath, url.Values{"request": {requestOf(t, consentA.url)}})
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, first.app.callbacks, 1)
	require.Empty(t, second.app.callbacks)

	// The second request is still waiting for its own sign-in.
	consentB := b.get(toProviderB.String())
	require.Equal(t, consentPath, consentB.url.Path, consentB.body)
	done = b.post(consentPath, url.Values{"request": {requestOf(t, consentB.url)}})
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
	done := b.post(consentPath, form)
	require.Equal(t, http.StatusOK, done.status, done.body)
	require.Len(t, f.app.callbacks, 1)
	require.NotEmpty(t, f.app.callbacks[0].Get("code"))

	again := b.post(consentPath, form)

	require.Equal(t, http.StatusBadRequest, again.status, again.body)
	require.Empty(t, again.url.Query().Get("code"))
	require.Len(t, f.app.callbacks, 1, "the app hears nothing more")
}

func TestDoubleSubmitOfCreateGroup(t *testing.T) {
	creator := &fakeCreator{}
	b, request, firstProvider := startGroupCreate(t, creator)
	again := submitGroup(b, request, "gardeners")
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

func TestConsentIssuesOneCode(t *testing.T) {
	kv, hook := newHookedStore(t)
	f := newBrowserFixtureWith(t, pearSetup{kv: kv})
	b := newTestBrowser(t, f.srv)
	consent := b.get(f.par(t, f.newFlow("client-state")))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	form := map[string]any{"request": requestOf(t, consent.url)}
	var second landing
	// Both submits have passed every check by the time either finishes.
	hook.once("Consume", interactionNamespace, func() {
		second = b.inertiaPostJSON(consentPath, form)
	})

	first := b.inertiaPostJSON(consentPath, form)

	require.Contains(t, second.header.Get("X-Inertia-Location"), "code=")
	requireExpired(t, first)
}

// requireExpired requires res to be the page that says the request is over.
func requireExpired(t *testing.T, res landing) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, res.status, res.body)
	require.Empty(t, res.header.Get("X-Inertia-Location"))
	res.res.AssertInertia("Error").AssertProp("error.message", msgRequestExpired)
}

// What is approved is what was checked: a page in another tab may name another
// account after the checks.
func TestConsentIsForTheAccountThatWasChecked(t *testing.T) {
	kv, hook := newHookedStore(t)
	f := newBrowserFixtureWith(t, pearSetup{kv: kv})
	b := newTestBrowser(t, f.srv)
	consent := b.get(f.par(t, f.newFlow("client-state")))
	request := requestOf(t, consent.url)
	var other landing
	hook.once("Consume", interactionNamespace, func() {
		other = submitAccount(b, request, testAnother)
	})

	res := b.inertiaPostJSON(consentPath, map[string]any{"request": request})

	require.Equal(t, http.StatusConflict, other.status, other.body)
	requireExpired(t, res)
	require.Empty(t, f.app.callbacks)
}

// Turning a request down counts whatever another tab changed: the client hears
// of it, once.
func TestDenyingCountsWhateverChanged(t *testing.T) {
	kv, hook := newHookedStore(t)
	f := newBrowserFixtureWith(t, pearSetup{kv: kv})
	b := newTestBrowser(t, f.srv)
	consent := b.get(f.par(t, f.newFlow("client-state")))
	request := map[string]any{"request": requestOf(t, consent.url)}
	var other landing
	var changed atomic.Bool
	hook.before = func(op, namespace string) {
		if namespace == interactionNamespace && (op == "Consume" || op == "Delete") &&
			changed.CompareAndSwap(false, true) {
			other = submitAccount(b, requestOf(t, consent.url), testAnother)
		}
	}

	res := b.inertiaPostJSON(denyPath, request)

	require.Equal(t, http.StatusConflict, other.status, other.body)
	require.Equal(t, http.StatusConflict, res.status, res.body)
	require.Contains(t, res.header.Get("X-Inertia-Location"), "error=access_denied")
	requireExpired(t, b.inertiaPostJSON(denyPath, request))
}

// An app whose document can't be fetched right now doesn't end the request.
func TestUnreachableAppCanBeTriedAgain(t *testing.T) {
	f := newBrowserFixture(t)
	f.app.uncached = true
	b := newTestBrowser(t, f.srv)
	consent := b.get(f.par(t, f.newFlow("client-state")))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	request := map[string]any{"request": requestOf(t, consent.url)}

	f.app.down = true
	for _, res := range []landing{
		inertiaGet(b, consent.url.String()),
		b.inertiaPostJSON(consentPath, request),
		b.inertiaPostJSON(denyPath, request),
	} {
		require.Equal(t, http.StatusBadRequest, res.status, res.body)
		res.res.AssertInertia("Error").AssertProp("error.message", msgClientUnavailable)
	}

	f.app.down = false
	done := b.inertiaPostJSON(consentPath, request)
	require.Contains(t, done.header.Get("X-Inertia-Location"), "code=")
}

// Closing the tab can't leave a request that is over, but has no answer.
func TestApprovalOutlastsItsTab(t *testing.T) {
	kv, hook := newHookedStore(t)
	reader := metric.NewManualReader()
	f := newBrowserFixtureWith(t, pearSetup{
		kv: kv, meter: metric.NewMeterProvider(metric.WithReader(reader)).Meter(testMeter),
	})
	b := newTestBrowser(t, f.srv)
	consent := b.get(f.par(t, f.newFlow("client-state")))
	ctx, closeTab := context.WithCancel(t.Context())
	hook.once("Consume", interactionNamespace, closeTab)
	req := b.newRequest(
		http.MethodPost, consentPath, url.Values{"request": {requestOf(t, consent.url)}},
	)

	b.do(req.WithContext(ctx), false)

	require.Error(t, ctx.Err())
	require.EqualValues(t, 1, countsOf(t, reader)["oauth.callback.success"])
}

func TestFinishedRequestStaysFinished(t *testing.T) {
	for name, path := range map[string]string{"approved": consentPath, "denied": denyPath} {
		t.Run(name, func(t *testing.T) {
			// With a creator, so that every page is served.
			creator := &fakeCreator{}
			f := newBrowserFixtureWith(t, pearSetup{groups: creator, creator: creator})
			b := newTestBrowser(t, f.srv)
			start := f.par(t, f.newFlow("client-state"))
			consent := b.get(start)
			require.Equal(t, consentPath, consent.url.Path, consent.body)
			request := requestOf(t, consent.url)
			done := b.inertiaPostJSON(path, map[string]any{"request": request})
			require.Equal(t, http.StatusConflict, done.status, done.body)

			for _, page := range []string{
				pagePath(resumePath, request), pagePath(accountPath, request),
				pagePath(memberPath, request), pagePath(createGroupPath, request),
				pagePath(consentPath, request), start,
			} {
				requireExpired(t, inertiaGet(b, page))
			}
			for _, form := range []string{
				accountPath, memberPath, createGroupPath, consentPath, denyPath, connectPath,
			} {
				requireExpired(t, b.inertiaPostJSON(form, map[string]any{
					"request": request, "handle": "alice", "creator": testPerson,
					"displayName": "Gardeners", "provider": "openai.com",
				}))
			}
			require.Empty(t, f.app.callbacks)
			require.Empty(t, creator.created)
		})
	}
}

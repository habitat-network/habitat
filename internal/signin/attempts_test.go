package signin

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.laravel.com/webtest"

	"github.com/habitat-network/habitat/internal/webui"
)

// startURL is the route that starts a sign-in for did.
func startURL(did syntax.DID, returnPath string) string {
	return startPath + "?" + url.Values{
		"did": {did.String()}, "return": {returnPath},
	}.Encode()
}

// start starts a sign-in for did in b, returning the attempt and the URL the
// provider sends the browser back to.
func (f *fixture) start(
	t *testing.T, b *testBrowser, did syntax.DID, returnPath string,
) (AttemptID, string) {
	t.Helper()
	res := b.step(startURL(did, returnPath))
	require.NoError(t, f.startErr)
	return f.attempt, redirectOf(t, res).String()
}

// finish loads the URL the provider sends the browser back to.
func finish(b *testBrowser, callbackURL string) *webtest.Response {
	return b.client.Get(callbackURL)
}

func (f *fixture) isCompleted(
	t *testing.T, b *testBrowser, attempt AttemptID, did syntax.DID,
) bool {
	t.Helper()
	b.step(completedPath + "?" + url.Values{
		"attempt": {string(attempt)}, "did": {did.String()},
	}.Encode()).AssertOK()
	return f.completed
}

// requireUnknownState checks res refused a callback as not this browser's to
// finish.
func requireUnknownState(t *testing.T, res *webtest.Response) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, res.Status, res.Body)
	require.Contains(t, res.Body, "unknown or expired login state")
}

func TestSignInRoundTrip(t *testing.T) {
	const returnPath = "/ui/authorize?request=abc"
	for _, tc := range []struct {
		name    string
		inertia bool
	}{
		{name: "page load"},
		{name: "inertia visit", inertia: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			b := f.newBrowser(t)
			before := cookieNamed(t, b.step(probePath), webui.SessionCookie)

			var callbackURL string
			if tc.inertia {
				res := b.client.WithHeader("X-Inertia", "true").
					Get(testSessionBase + startURL(didA, returnPath))
				require.Equal(t, http.StatusConflict, res.Status, res.Body)
				callbackURL = res.Header.Get("X-Inertia-Location")
			} else {
				callbackURL = redirectOf(t, b.step(startURL(didA, returnPath))).String()
			}
			require.NoError(t, f.startErr)
			attempt := f.attempt
			require.NotEmpty(t, attempt)
			require.False(t, f.isCompleted(t, b, attempt, didA))

			res := finish(b, callbackURL)

			require.Equal(t, returnPath, redirectOf(t, res).String())
			require.NotEqual(t, before, cookieNamed(t, res, webui.SessionCookie))
			require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
			require.True(t, f.isCompleted(t, b, attempt, didA))
			require.False(t, f.isCompleted(t, b, attempt, didB))
			require.False(t, f.isCompleted(t, b, "unknown", didA))
		})
	}
}

func TestCompletedNeedsThemSignedIn(t *testing.T) {
	// signedIn finishes a sign-in as didA.
	signedIn := func(t *testing.T) (*fixture, *testBrowser, AttemptID) {
		t.Helper()
		f := newFixture(t)
		b := f.newBrowser(t)
		attempt, callbackURL := f.start(t, b, didA, "/")
		redirectOf(t, finish(b, callbackURL))
		require.True(t, f.isCompleted(t, b, attempt, didA))
		return f, b, attempt
	}

	t.Run("signed out", func(t *testing.T) {
		f, b, attempt := signedIn(t)
		// Someone else stays, so that the browser is still the same one.
		f.signInAs(t, b, didB)

		signOut(b, "/", didA)

		require.False(t, f.isCompleted(t, b, attempt, didA))
	})

	t.Run("12 hours later", func(t *testing.T) {
		f, b, attempt := signedIn(t)

		f.now = f.now.Add(12*time.Hour + time.Second)

		require.False(t, f.isCompleted(t, b, attempt, didA))
	})

	t.Run("another browser", func(t *testing.T) {
		f, _, attempt := signedIn(t)
		other := f.newBrowser(t)
		f.signInAs(t, other, didA)

		require.False(t, f.isCompleted(t, other, attempt, didA))
	})
}

func TestCallbackIsUsedOnce(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	attempt, callbackURL := f.start(t, b, didA, "/")
	redirectOf(t, finish(b, callbackURL))

	requireUnknownState(t, finish(b, callbackURL))

	require.True(t, f.isCompleted(t, b, attempt, didA))
}

func TestCallbackBelongsToItsBrowser(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	attempt, callbackURL := f.start(t, b, didA, "/")
	other := f.newBrowser(t)

	requireUnknownState(t, finish(other, callbackURL))

	require.Empty(t, f.probe(t, other))
	redirectOf(t, finish(b, callbackURL))
	require.True(t, f.isCompleted(t, b, attempt, didA))
}

func TestCallbackUnknownState(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	f.start(t, b, didA, "/")

	for _, path := range []string{CallbackPath, CallbackPath + "?state=unknown"} {
		requireUnknownState(t, b.step(path))
	}
	require.Empty(t, f.probe(t, b))
}

// An attempt that expires while the provider is being asked signs no one in.
func TestCallbackAttemptExpiresMeanwhile(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	attempt, callbackURL := f.start(t, b, didA, "/")
	f.provider.onExchange = func() {
		require.NoError(t,
			f.attempts.Namespace(attemptNamespace).Delete(t.Context(), attemptKey(attempt)))
	}

	requireUnknownState(t, finish(b, callbackURL))

	require.Empty(t, f.probe(t, b))
	require.False(t, f.isCompleted(t, b, attempt, didA))
}

func TestFailedSignInCompletesNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fail    func(f *fixture)
		status  int
		message string // "" for a server error, whose message is hidden
	}{
		{
			name:    "wrong account",
			fail:    func(f *fixture) { f.provider.instead = didB },
			status:  http.StatusUnauthorized,
			message: "signed in with a different account",
		},
		{
			name:   "exchange fails",
			fail:   func(f *fixture) { f.provider.exchangeErr = errors.New("denied") },
			status: http.StatusInternalServerError,
		},
		{
			name:   "attempt not saved",
			fail:   func(f *fixture) { *f.attempts.prefix = attemptKey("") },
			status: http.StatusInternalServerError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			b := f.newBrowser(t)
			attempt, callbackURL := f.start(t, b, didA, "/")
			tc.fail(f)

			res := finish(b, callbackURL)

			require.Equal(t, tc.status, res.Status, res.Body)
			require.Contains(t, res.Body, tc.message)
			require.Empty(t, f.probe(t, b))
			require.False(t, f.isCompleted(t, b, attempt, didA))
		})
	}
}

func TestStartFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(f *fixture)
	}{
		{
			name: "whose account unknown",
			fail: func(f *fixture) { f.organizationErr = errors.New("database is down") },
		},
		{
			name: "authorize fails",
			fail: func(f *fixture) { f.provider.authorizeErr = errors.New("unreachable") },
		},
		{name: "no state", fail: func(f *fixture) { f.provider.noState = true }},
		{name: "attempt not saved", fail: func(f *fixture) { *f.attempts.prefix = attemptKey("") }},
		{name: "state not saved", fail: func(f *fixture) { *f.attempts.prefix = stateKey("") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			b := f.newBrowser(t)
			tc.fail(f)

			b.step(startURL(didA, "/")).AssertOK()

			require.Error(t, f.startErr)
			require.Nil(t, f.startRes)
			require.Empty(t, f.attempt)
			require.Equal(t, msgCannotStart, StartMessage(f.startErr))
		})
	}
}

// A provider would sign an organization's account in like any other, so Start
// refuses it before asking one.
func TestStartRefusesOrganizations(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	f.organization = didA

	b.step(startURL(didA, "/")).AssertOK()

	require.ErrorIs(t, f.startErr, ErrOrganization)
	require.Equal(t, "Sign in as a person, not an organization.", StartMessage(f.startErr))
	require.Nil(t, f.startRes)
	require.Zero(t, f.provider.asked)
	require.Empty(t, f.probe(t, b))
}

func TestParallelAttempts(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	first, firstCallback := f.start(t, b, didA, "/first")
	second, secondCallback := f.start(t, b, didB, "/second")

	require.Equal(t, "/second", redirectOf(t, finish(b, secondCallback)).String())
	require.Equal(t, "/first", redirectOf(t, finish(b, firstCallback)).String())

	require.True(t, f.isCompleted(t, b, first, didA))
	require.True(t, f.isCompleted(t, b, second, didB))
}

func TestStartKeepsReturnOnPear(t *testing.T) {
	f := newFixture(t)
	b := f.newBrowser(t)
	_, callbackURL := f.start(t, b, didA, "//evil.example")

	require.Equal(t, "/", redirectOf(t, finish(b, callbackURL)).String())
}

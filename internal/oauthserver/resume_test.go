package oauthserver

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"golang.org/x/oauth2"

	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
)

const msgSignInMismatch = "login no longer matches the authorization request"

// startRequest pushes a request for did and takes b to the provider for it. It
// returns the request's key and the URL the provider sends b back to.
func (f *sessionFixture) startRequest(
	t *testing.T, b *testBrowser, did syntax.DID,
) (requestKey, callbackURL string) {
	t.Helper()
	start, err := url.Parse(f.parWith(
		t, f.newFlow("client-state"), url.Values{"login_hint": {did.String()}},
	))
	require.NoError(t, err)
	provider := redirectOf(t, b.step(start.String()))
	return start.Query().Get("request_uri"), redirectOf(t, b.step(provider.String())).String()
}

// requireAtConsent requires that loading u leads b to consent for requestKey.
func requireAtConsent(t *testing.T, b *testBrowser, u, requestKey string) {
	t.Helper()
	page := b.get(u)
	require.Equal(t, http.StatusOK, page.status, page.body)
	require.Equal(t, consentPath, page.url.Path, page.body)
	require.Equal(t, requestKey, requestOf(t, page.url))
}

func TestCallbackReturnsToTheRequest(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	requestKey, callbackURL := f.startRequest(t, b, didA)

	resume := redirectOf(t, b.step(callbackURL))
	require.Equal(t, pagePath(resumePath, requestKey), resume.String())

	consent := redirectOf(t, b.step(resume.String()))
	require.Equal(t, pagePath(consentPath, requestKey), consent.String())
}

func TestResumeAgainGoesToConsent(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	requestKey, callbackURL := f.startRequest(t, b, didA)
	requireAtConsent(t, b, callbackURL, requestKey)

	requireAtConsent(t, b, pagePath(resumePath, requestKey), requestKey)
}

// startGroupCreate takes a browser through a prompt=create request up to, but
// not including, the provider. It returns the browser, the request's key and
// the provider's URL.
func startGroupCreate(
	t *testing.T, creator *fakeCreator,
) (b *testBrowser, requestKey, providerURL string) {
	t.Helper()
	pds := login_testutil.NewPassthroughProvider(t)
	o, err := NewOAuthServer(
		encrypt.TestKey,
		&login.Router{Pds: pds},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		creator,
		creator,
		nil,
	)
	require.NoError(t, err)
	srv := newOAuthTestServer(t, o, nil)
	pds.RedirectURI = srv.URL + "/oauth-callback"
	f := browserFixture{o: o, srv: srv, app: newTestClientApp(t, "atproto")}
	b = newTestBrowser(t, srv)
	flow := f.newFlow("client-state")
	form := b.get(
		flow.config.AuthCodeURL(flow.state, oauth2.S256ChallengeOption(flow.verifier)) +
			"&prompt=create",
	)
	require.Equal(t, createGroupPath, form.url.Path, form.body)
	requestKey = requestOf(t, form.url)
	toProvider := b.inertiaPost("/oauth/create-group", url.Values{
		"request":     {requestKey},
		"creator":     {"alice.example.com"},
		"handle":      {"gardeners"},
		"displayName": {"Gardeners"},
	})
	require.Equal(t, http.StatusConflict, toProvider.status, toProvider.body)
	return b, requestKey, toProvider.header.Get("X-Inertia-Location")
}

func TestResumeCreatesTheGroupOnce(t *testing.T) {
	creator := &fakeCreator{}
	b, requestKey, providerURL := startGroupCreate(t, creator)
	requireAtConsent(t, b, providerURL, requestKey)
	require.Len(t, creator.created, 1)

	requireAtConsent(t, b, pagePath(resumePath, requestKey), requestKey)

	require.Len(t, creator.created, 1)
}

// Two requests waiting for the same person each need their own sign-in.
func TestSignInForOneRequestDoesNotSatisfyAnother(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	requestA, callbackA := f.startRequest(t, b, didA)
	requestB, callbackB := f.startRequest(t, b, didA)

	requireAtConsent(t, b, callbackA, requestA)

	requireError(b, pagePath(resumePath, requestB), http.StatusBadRequest, msgSignInMismatch)
	requireError(b, pagePath(consentPath, requestB), http.StatusUnauthorized, msgNotSignedIn)

	requireAtConsent(t, b, callbackB, requestB)
}

func TestResumeNeedsTheSignIn(t *testing.T) {
	for _, tc := range []struct {
		name string
		// meanwhile happens while Alice is at the provider.
		meanwhile func(f *sessionFixture, b *testBrowser, requestKey string)
		callback  int
	}{
		{
			name: "provider refused",
			meanwhile: func(f *sessionFixture, _ *testBrowser, _ string) {
				f.providerErr = errors.New("access denied")
			},
			callback: http.StatusInternalServerError,
		},
		{
			name: "someone else signed in",
			meanwhile: func(f *sessionFixture, _ *testBrowser, _ string) {
				f.providerSignsIn = didB
			},
			callback: http.StatusUnauthorized,
		},
		{
			name: "subject changed",
			meanwhile: func(_ *sessionFixture, b *testBrowser, requestKey string) {
				// A group's page asks who signs in for it, so no new sign-in
				// replaces Alice's.
				page := b.get("/oauth/authorize?" + url.Values{
					"request_uri": {requestKey}, "disambiguation": {testGroup.String()},
				}.Encode())
				require.Equal(b.t, opensocialPath, page.url.Path, page.body)
			},
			callback: http.StatusSeeOther,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSessionFixture(t)
			b := newTestBrowser(t, f.srv)
			requestKey, callbackURL := f.startRequest(t, b, didA)
			tc.meanwhile(f, b, requestKey)
			callback := b.step(callbackURL)
			require.Equal(t, tc.callback, callback.status, callback.body)

			requireError(
				b, pagePath(resumePath, requestKey), http.StatusBadRequest, msgSignInMismatch,
			)
			requireError(
				b, pagePath(consentPath, requestKey), http.StatusUnauthorized, msgNotSignedIn,
			)
		})
	}
}

func TestResumeBelongsToItsBrowser(t *testing.T) {
	f := newSessionFixture(t)
	owner := newTestBrowser(t, f.srv)
	requestKey, callbackURL := f.startRequest(t, owner, didA)
	resume := redirectOf(t, owner.step(callbackURL)).String()

	other := newTestBrowser(t, f.srv)
	requireError(other, resume, http.StatusBadRequest, msgRequestExpired)

	requireAtConsent(t, owner, resume, requestKey)
}

// unreachableGroups fails to say which accounts are groups.
type unreachableGroups struct {
	Groups
}

func (unreachableGroups) IsGroup(context.Context, syntax.DID) (bool, error) {
	return false, errors.New("database is down")
}

// A load that a failed lookup stopped doesn't use up the sign-in.
func TestResumeCanBeRetried(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	requestKey, callbackURL := f.startRequest(t, b, didA)
	resume := redirectOf(t, b.step(callbackURL)).String()
	groups := f.o.groups
	f.o.groups = unreachableGroups{groups}
	failed := b.step(resume)
	require.Equal(t, http.StatusInternalServerError, failed.status, failed.body)

	f.o.groups = groups

	requireAtConsent(t, b, resume, requestKey)
}

// meanwhileGroups runs meanwhile once, when it is next asked about an account:
// for resume, between checking the step and taking it.
type meanwhileGroups struct {
	Groups
	meanwhile func()
}

func (g *meanwhileGroups) IsGroup(ctx context.Context, did syntax.DID) (bool, error) {
	if run := g.meanwhile; run != nil {
		g.meanwhile = nil
		run()
	}
	return g.Groups.IsGroup(ctx, did)
}

// A sign-in started while an older one is being resumed is the one that counts.
func TestResumeLeavesANewerSignIn(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	requestKey, callbackURL := f.startRequest(t, b, didA)
	resume := redirectOf(t, b.step(callbackURL)).String()
	var newer landing
	f.o.groups = &meanwhileGroups{Groups: f.o.groups, meanwhile: func() {
		newer = b.step("/oauth/authorize?" + url.Values{"request_uri": {requestKey}}.Encode())
	}}

	requireError(b, resume, http.StatusBadRequest, msgSignInMismatch)

	requireError(b, pagePath(consentPath, requestKey), http.StatusUnauthorized, msgNotSignedIn)
	requireAtConsent(t, b, redirectOf(t, newer).String(), requestKey)
}

// Of two loads at once, one creates the group. It finishes even though the
// browser gave up on it for the other.
func TestResumeTwiceAtOnceCreatesTheGroupOnce(t *testing.T) {
	creator := &fakeCreator{}
	b, requestKey, providerURL := startGroupCreate(t, creator)
	resume := redirectOf(t, b.step(redirectOf(t, b.step(providerURL)).String())).String()
	ctx, cancel := context.WithCancel(t.Context())
	var second landing
	creator.meanwhile = func() {
		creator.meanwhile = nil
		second = b.step(resume)
		cancel()
	}

	b.do(b.newRequest(http.MethodGet, resume, nil).WithContext(ctx), false)

	require.Equal(t, pagePath(consentPath, requestKey), redirectOf(t, second).String())
	requireAtConsent(t, b, resume, requestKey)
	require.Len(t, creator.created, 1)
}

func TestResumeAfterSigningOut(t *testing.T) {
	t.Run("someone else stays signed in", func(t *testing.T) {
		f := newSessionFixture(t)
		b := newTestBrowser(t, f.srv)
		f.signInAs(t, b, didB)
		requestKey, callbackURL := f.startRequest(t, b, didA)
		resume := redirectOf(t, b.step(callbackURL)).String()

		signOut(b, "/", didA)

		requireError(b, resume, http.StatusBadRequest, msgSignInMismatch)
		requireError(b, pagePath(consentPath, requestKey), http.StatusUnauthorized, msgNotSignedIn)
	})

	// Signing the last person out ends the session the request belongs to.
	t.Run("no one stays signed in", func(t *testing.T) {
		f := newSessionFixture(t)
		b := newTestBrowser(t, f.srv)
		requestKey, callbackURL := f.startRequest(t, b, didA)
		resume := redirectOf(t, b.step(callbackURL)).String()

		signOut(b, "/", didA)

		requireError(b, resume, http.StatusBadRequest, msgRequestExpired)
		requireError(b, pagePath(consentPath, requestKey), http.StatusBadRequest, msgRequestExpired)
	})
}

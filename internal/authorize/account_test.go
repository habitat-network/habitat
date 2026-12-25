package authorize

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/signin"
)

// accountDoor is an authorization endpoint, for tests of what both do.
type accountDoor struct {
	// flow is a request of a client that comes through the door.
	flow func(t *testing.T, f *sessionFixture) pkceFlow
	// clientName is what that client calls itself.
	clientName string
}

var accountDoors = map[string]accountDoor{
	"atproto": {
		flow:       func(_ *testing.T, f *sessionFixture) pkceFlow { return f.newFlow("client-state") },
		clientName: testAppName,
	},
	"MCP": {
		flow: func(t *testing.T, f *sessionFixture) pkceFlow {
			t.Helper()
			return f.atMCPDoor(f.registerApp(t))
		},
		clientName: "Claude",
	},
}

// openAccountPage starts flow in b, which must land on the account page, and
// returns the request's key. params are added to the request.
func openAccountPage(
	t *testing.T, b *testBrowser, flow pkceFlow, params url.Values,
) string {
	t.Helper()
	page := b.get(unpushedURL(t, flow, params))
	require.Equal(t, http.StatusOK, page.status, page.body)
	require.Equal(t, accountPath, page.url.Path, page.body)
	return requestOf(t, page.url)
}

// readOnlyStore is a store that can't be written to.
type readOnlyStore struct {
	keyval.Store
}

func (readOnlyStore) Put(context.Context, string, any, time.Duration) error {
	return errors.New("store is down")
}

// noHint is a request that doesn't say who is signing in.
var noHint = url.Values{"login_hint": {""}}

// submitAccount posts the account page's form as pear-pages does.
func submitAccount(b *testBrowser, request, handle string) landing {
	b.t.Helper()
	return b.inertiaPostJSON(accountPath, map[string]string{
		"request": request, "handle": handle,
	})
}

func TestAccountPage(t *testing.T) {
	// Not an identifier, so it names no account and the page still asks.
	hint := "@" + handleB.String()
	for name, door := range accountDoors {
		t.Run(name, func(t *testing.T) {
			setup := func(t *testing.T) (*sessionFixture, *testBrowser, string) {
				t.Helper()
				f := newSessionFixture(t)
				b := newTestBrowser(t, f.srv)
				return f, b, openAccountPage(t, b, door.flow(t, f), url.Values{
					"login_hint": {hint},
				})
			}

			t.Run("props", func(t *testing.T) {
				_, b, request := setup(t)
				b.visit(pagePath(accountPath, request)).
					AssertInertia("authorize/account").
					AssertProp("request", request).
					AssertProp("loginHint", hint).
					AssertProp("clientName", door.clientName).
					// Anyone can choose that name, so the page says this too.
					AssertProp("redirectTarget", "127.0.0.1")
			})

			for name, tt := range map[string]struct {
				handle, message string
				startErr        error
			}{
				"empty handle":   {handle: "", message: "Enter your handle."},
				"unknown handle": {handle: unknownHandle, message: signin.MsgAccountNotFound},
				"provider can't start": {
					handle: handleA.String(), message: msgCannotStart,
					startErr: errors.New("provider is down"),
				},
			} {
				t.Run(name, func(t *testing.T) {
					f, b, request := setup(t)
					f.startErr = tt.startErr

					res := submitAccount(b, request, tt.handle)

					require.Equal(t, http.StatusFound, res.status, res.body)
					require.Equal(t, pagePath(accountPath, request), res.header.Get("Location"))
					b.visit(res.header.Get("Location")).
						AssertInertia("authorize/account").
						AssertProp("errors", map[string]string{"handle": tt.message})
				})
			}

			// None of these is about the handle.
			for name, tt := range map[string]struct {
				handle syntax.Handle
				fail   func(s *Service)
			}{
				"group lookup fails": {handleA, func(s *Service) {
					s.groups = unreachableGroups{s.groups}
				}},
				"saving the hint fails": {handleGroup, func(s *Service) {
					s.flows.kv = readOnlyStore{s.flows.kv}
				}},
			} {
				t.Run(name, func(t *testing.T) {
					f, b, request := setup(t)
					tt.fail(f.o.authorize)
					res := submitAccount(b, request, tt.handle.String())
					require.Equal(t, http.StatusInternalServerError, res.status, res.body)
				})
			}

			t.Run("a person signs in", func(t *testing.T) {
				f, b, request := setup(t)
				res := submitAccount(b, request, handleA.String())
				require.Equal(t, http.StatusConflict, res.status, res.body)
				requireAtConsent(t, b, res.header.Get("X-Inertia-Location"), request)
				require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
			})

			t.Run("a group asks for a member", func(t *testing.T) {
				f, b, request := setup(t)
				res := submitAccount(b, request, handleGroup.String())
				require.Equal(t, pagePath(memberPath, request), redirectOf(t, res).String())
				b.visit(pagePath(memberPath, request)).
					AssertInertia("authorize/member").
					AssertProp("orgProfile.displayName", "Gardeners").
					// The hint was about the account.
					AssertProp("member", "").
					AssertProp("memberFixed", false)

				res = b.inertiaPost(memberPath, url.Values{
					"request": {request}, "handle": {handleA.String()},
				})
				require.Equal(t, http.StatusConflict, res.status, res.body)
				consent := b.get(res.header.Get("X-Inertia-Location"))
				require.Equal(t, pagePath(consentPath, request), consent.url.RequestURI())
				require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
			})
		})
	}
}

// The field starts with what the client said, where that didn't settle who is
// signing in.
func TestAccountPageStartsWithTheHint(t *testing.T) {
	f := newSessionFixture(t)
	for name, tt := range map[string]struct {
		start string
		want  string
	}{
		"no hint": {unpushedURL(t, f.newFlow("client-state"), noHint), ""},
		"atproto, as handle": {
			unpushedURL(t, f.newFlow("client-state"), url.Values{
				"login_hint": {""}, "handle": {"@" + handleA.String()},
			}), "@" + handleA.String(),
		},
		// Beside a pushed request, the hint isn't part of the request.
		"atproto, beside a pushed request": {
			authorizeURL(t, f.parWith(t, f.newFlow("client-state"), noHint), url.Values{
				"login_hint": {handleB.String()},
			}), handleB.String(),
		},
		"MCP": {
			unpushedURL(t, f.atMCPDoor(f.registerApp(t)), url.Values{
				"login_hint": {handleB.String()},
			}), handleB.String(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newTestBrowser(t, f.srv)
			page := b.get(tt.start)
			require.Equal(t, accountPath, page.url.Path, page.body)
			b.visit(page.url.String()).AssertProp("loginHint", tt.want)
		})
	}
}

// The account page can be posted at any time, also once someone has signed in
// for the request. That mustn't get the app a code for an account which hasn't
// signed in.
func TestChangingTheAccountNeedsANewSignIn(t *testing.T) {
	for name, door := range accountDoors {
		t.Run(name, func(t *testing.T) {
			f := newSessionFixture(t)
			b := newTestBrowser(t, f.srv)
			flow := door.flow(t, f)
			request := openAccountPage(t, b, flow, noHint)
			alice := submitAccount(b, request, handleA.String())
			requireAtConsent(t, b, alice.header.Get("X-Inertia-Location"), request)

			requireNotApproved := func() {
				t.Helper()
				requireError(
					b, pagePath(consentPath, request), http.StatusBadRequest, msgSignInMismatch,
				)
				refused := b.post(consentPath, url.Values{"request": {request}})
				require.Equal(t, http.StatusBadRequest, refused.status, refused.body)
				require.Empty(t, f.app.callbacks)
			}
			// Alice may sign in for the group, but hasn't for this request.
			redirectOf(t, submitAccount(b, request, handleGroup.String()))
			requireNotApproved()
			bob := submitAccount(b, request, handleB.String())
			require.Equal(t, http.StatusConflict, bob.status, bob.body)
			requireNotApproved()

			requireAtConsent(t, b, bob.header.Get("X-Inertia-Location"), request)
			code := approveRequest(t, b, request).Query().Get("code")
			token, ok, err := f.o.ValidateRaw(t.Context(), f.exchange(t, flow, code).AccessToken)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, didB, token.Subject)

			after := submitAccount(b, request, handleA.String())
			require.Equal(t, http.StatusBadRequest, after.status, "a finished request is over")
		})
	}
}

func TestAccountPageBelongsToItsBrowser(t *testing.T) {
	f := newSessionFixture(t)
	owner, other := newTestBrowser(t, f.srv), newTestBrowser(t, f.srv)
	request := openAccountPage(t, owner, f.newFlow("client-state"), noHint)

	requireError(other, pagePath(accountPath, request), http.StatusBadRequest, msgRequestExpired)
	res := submitAccount(other, request, handleB.String())
	require.Equal(t, http.StatusBadRequest, res.status, res.body)

	alice := submitAccount(owner, request, handleA.String())
	requireAtConsent(t, owner, alice.header.Get("X-Inertia-Location"), request)
}

// The disambiguation parameter used to choose the account of a request, before
// pear checked whose browser it was in.
func TestAuthorizeIgnoresDisambiguation(t *testing.T) {
	f := newSessionFixture(t)
	bob := url.Values{"disambiguation": {handleB.String()}}

	t.Run("request that names someone", func(t *testing.T) {
		b := newTestBrowser(t, f.srv)
		start := f.parWith(t, f.newFlow("client-state"), url.Values{
			"login_hint": {didA.String()},
		})
		page := b.get(authorizeURL(t, start, bob))
		require.Equal(t, consentPath, page.url.Path, page.body)
		require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
	})

	t.Run("request that names no one", func(t *testing.T) {
		b := newTestBrowser(t, f.srv)
		start := f.parWith(t, f.newFlow("client-state"), noHint)
		page := b.get(authorizeURL(t, start, bob))
		require.Equal(t, accountPath, page.url.Path, page.body)
		b.visit(page.url.String()).AssertProp("loginHint", "")
	})
}

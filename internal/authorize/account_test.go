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

// readOnlyStore is a store whose entries can't be changed.
type readOnlyStore struct {
	keyval.Store
}

func (readOnlyStore) PutIfPresent(context.Context, string, any, time.Duration) error {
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
				"saving the account fails": {handleGroup, func(s *Service) {
					s.interactions.kv = readOnlyStore{s.interactions.kv}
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

			// requireNotApproved requires that approving issues nothing, and that
			// both it and the consent page lead to next.
			requireNotApproved := func(next string) {
				t.Helper()
				page := redirectOf(t, b.step(pagePath(consentPath, request)))
				require.Equal(t, next, page.Path)
				refused := redirectOf(t, b.do(b.newRequest(
					http.MethodPost, consentPath, url.Values{"request": {request}},
				), false))
				require.Equal(t, next, refused.Path)
				require.Empty(t, f.app.callbacks)
			}
			// Alice may sign in for the group, but hasn't for this request.
			redirectOf(t, submitAccount(b, request, handleGroup.String()))
			requireNotApproved(memberPath)
			bob := submitAccount(b, request, handleB.String())
			require.Equal(t, http.StatusConflict, bob.status, bob.body)
			requireNotApproved("/authorize")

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

// anyMember is a group whose members are didA and didB.
type anyMember struct {
	fakeGroups
}

func (anyMember) IsMember(_ context.Context, group, actor syntax.DID) (bool, error) {
	return group == testGroup && (actor == didA || actor == didB), nil
}

func (anyMember) AuthorizeGroupScopes(
	_ context.Context, _, _ syntax.DID, requested []string,
) ([]string, error) {
	return requested, nil
}

func TestChangingTheMemberNeedsANewSignIn(t *testing.T) {
	f := newSessionFixture(t)
	f.o.authorize.groups = anyMember{}
	b := newTestBrowser(t, f.srv)
	flow := f.newFlow("client-state")
	page := b.get(f.authorizeURL(flow, testGroup))
	require.Equal(t, memberPath, page.url.Path, page.body)
	request := requestOf(t, page.url)
	signInMember := func(did syntax.DID) landing {
		return b.inertiaPost(memberPath, url.Values{"request": {request}, "handle": {did.String()}})
	}
	alice := signInMember(didA)
	requireAtConsent(t, b, alice.header.Get("X-Inertia-Location"), request)

	bob := signInMember(didB)

	require.Equal(t, http.StatusConflict, bob.status, bob.body)
	f.redirectsToProvider(t, b, pagePath(consentPath, request))
	refused := b.inertiaPost(consentPath, url.Values{"request": {request}})
	require.Contains(t, refused.header.Get("X-Inertia-Location"), "/authorize?state=")
	require.Empty(t, f.app.callbacks)

	requireAtConsent(t, b, bob.header.Get("X-Inertia-Location"), request)
	code := approveRequest(t, b, request).Query().Get("code")
	token, ok, err := f.o.ValidateRaw(t.Context(), f.exchange(t, flow, code).AccessToken)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, testGroup, token.Subject)
	require.Equal(t, didB, token.Authorizer)
}

// Naming someone who isn't a member changes nothing, so the next answer is asked
// for as before.
func TestNamingANonMemberCanBeCorrected(t *testing.T) {
	f := newSessionFixture(t)
	f.o.authorize.groups = anyMember{}
	b := newTestBrowser(t, f.srv)
	page := b.get(f.authorizeURL(f.newFlow("client-state"), testGroup))
	request := requestOf(t, page.url)

	res := b.inertiaPost(memberPath, url.Values{
		"request": {request}, "handle": {didC.String()},
	})

	require.Equal(t, http.StatusUnauthorized, res.status, res.body)
	resume := b.step(pagePath(resumePath, request))
	require.Equal(t, pagePath(memberPath, request), redirectOf(t, resume).String())
}

// A page left open from before another tab changed who the request is for
// approves nothing: the person sees the page for who it is now first.
func TestOldConsentPageApprovesNothing(t *testing.T) {
	for name, tt := range map[string]struct {
		hint   syntax.DID
		groups Groups
		// signIn answers the page that asks who the request is for.
		signIn          func(b *testBrowser, request string, did syntax.DID) landing
		account, member syntax.DID
	}{
		"another account": {
			groups: fakeGroups{},
			signIn: func(b *testBrowser, request string, did syntax.DID) landing {
				return submitAccount(b, request, did.String())
			},
			account: didB,
		},
		"another member of the group": {
			hint: testGroup, groups: anyMember{},
			signIn: func(b *testBrowser, request string, did syntax.DID) landing {
				return b.inertiaPost(memberPath, url.Values{
					"request": {request}, "handle": {did.String()},
				})
			},
			account: testGroup, member: didB,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSessionFixture(t)
			f.o.authorize.groups = tt.groups
			b := newTestBrowser(t, f.srv)
			flow := f.newFlow("client-state")
			request := requestOf(t, b.get(f.authorizeURL(flow, tt.hint)).url)
			alice := tt.signIn(b, request, didA)
			requireAtConsent(t, b, alice.header.Get("X-Inertia-Location"), request)
			old := consentFields(b, request)
			bob := tt.signIn(b, request, didB)
			requireAtConsent(t, b, bob.header.Get("X-Inertia-Location"), request)

			res := b.inertiaPost(consentPath, old)

			require.Empty(t, res.header.Get("X-Inertia-Location"))
			require.Equal(t, pagePath(consentPath, request), redirectOf(t, res).String())
			code := approveRequest(t, b, request).Query().Get("code")
			token, ok, err := f.o.ValidateRaw(t.Context(), f.exchange(t, flow, code).AccessToken)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, tt.account, token.Subject)
			require.Equal(t, tt.member, token.Authorizer)
		})
	}
}

// Someone who left the group since they signed in for it approves nothing.
func TestConsentNeedsAMember(t *testing.T) {
	f := newSessionFixture(t)
	f.o.authorize.groups = anyMember{}
	b := newTestBrowser(t, f.srv)
	page := b.get(f.authorizeURL(f.newFlow("client-state"), testGroup))
	request := requestOf(t, page.url)
	alice := b.inertiaPost(memberPath, url.Values{
		"request": {request}, "handle": {didA.String()},
	})
	f.o.authorize.groups = formerMember{}
	res := b.step(pagePath(resumePath, request))
	require.Equal(t, http.StatusUnauthorized, res.status, "before signing in: %s", res.body)
	f.o.authorize.groups = anyMember{}
	requireAtConsent(t, b, alice.header.Get("X-Inertia-Location"), request)

	f.o.authorize.groups = formerMember{}

	res = b.step(pagePath(consentPath, request))
	require.Equal(t, http.StatusUnauthorized, res.status, res.body)
	res = b.inertiaPost(consentPath, url.Values{"request": {request}})
	require.Equal(t, http.StatusUnauthorized, res.status, res.body)
	require.Empty(t, f.app.callbacks)
}

// formerMember is anyMember once everyone left.
type formerMember struct {
	anyMember
}

func (formerMember) IsMember(context.Context, syntax.DID, syntax.DID) (bool, error) {
	return false, nil
}

// The member page is about a group, so a request for a person passes it by.
func TestMemberPageNeedsAGroup(t *testing.T) {
	f := newSessionFixture(t)
	b := newTestBrowser(t, f.srv)
	request := openAccountPage(t, b, f.newFlow("client-state"), noHint)
	require.Equal(t, accountPath, redirectOf(t, b.step(pagePath(memberPath, request))).Path)

	alice := submitAccount(b, request, handleA.String())
	res := b.inertiaPost(memberPath, url.Values{"request": {request}, "handle": {didB.String()}})
	require.Equal(t, http.StatusConflict, res.status, res.body)

	requireAtConsent(t, b, alice.header.Get("X-Inertia-Location"), request)
	require.Equal(t, []syntax.DID{didA}, f.probe(t, b))
}

// When a provider can't start, the page that asks who is signing in says so,
// and takes another answer.
func TestProviderCannotStart(t *testing.T) {
	setup := func(t *testing.T) (*sessionFixture, *testBrowser) {
		t.Helper()
		f := newSessionFixture(t)
		f.o.authorize.groupCreator = &fakeCreator{}
		return f, newTestBrowser(t, f.srv)
	}
	requireAsksAgain := func(t *testing.T, b *testBrowser, res landing, page, field string) {
		t.Helper()
		require.Equal(t, http.StatusFound, res.status, res.body)
		back, err := url.Parse(res.header.Get("Location"))
		require.NoError(t, err)
		require.Equal(t, page, back.Path)
		b.visit(back.String()).AssertProp("errors", map[string]string{field: msgCannotStart})
		// Coming back later asks too, rather than trying the same person again.
		again := redirectOf(t, b.step(pagePath(resumePath, requestOf(t, back))))
		require.Equal(t, page, again.Path)
	}

	t.Run("request with a hint", func(t *testing.T) {
		f, b := setup(t)
		f.startErr = errors.New("provider is down")
		res := b.step(f.authorizeURL(f.newFlow("client-state"), didA))
		requireAsksAgain(t, b, res, accountPath, "handle")
		b.visit(res.header.Get("Location")).AssertProp("loginHint", didA.String())
	})

	t.Run("account page", func(t *testing.T) {
		f, b := setup(t)
		request := openAccountPage(t, b, f.newFlow("client-state"), noHint)
		f.startErr = errors.New("provider is down")
		requireAsksAgain(t, b, submitAccount(b, request, handleA.String()), accountPath, "handle")

		f.startErr = nil
		bob := submitAccount(b, request, handleB.String())
		requireAtConsent(t, b, bob.header.Get("X-Inertia-Location"), request)
	})

	t.Run("member page", func(t *testing.T) {
		f, b := setup(t)
		page := b.get(f.authorizeURL(f.newFlow("client-state"), testGroup))
		f.startErr = errors.New("provider is down")
		res := b.inertiaPost(memberPath, url.Values{
			"request": {requestOf(t, page.url)}, "handle": {didA.String()},
		})
		requireAsksAgain(t, b, res, memberPath, "handle")
	})

	t.Run("create-group page", func(t *testing.T) {
		f, b := setup(t)
		page := b.get(unpushedURL(t, f.newFlow("client-state"), url.Values{
			"login_hint": {""}, "prompt": {"create"},
		}))
		require.Equal(t, createGroupPath, page.url.Path, page.body)
		f.startErr = errors.New("provider is down")
		res := b.inertiaPost(createGroupPath, url.Values{
			"request": {requestOf(t, page.url)}, "creator": {handleA.String()},
			"handle": {"gardeners"}, "displayName": {"Gardeners"},
		})
		requireAsksAgain(t, b, res, createGroupPath, "creator")
	})
}

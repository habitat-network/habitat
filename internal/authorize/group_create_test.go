package authorize

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/hive"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/signin"
)

// The dummy directory resolves every handle to this DID.
const testCreator = syntax.DID("did:web:example.did.com")

// fakeCreator creates testGroup with its creator as the one member, who
// holds whatever they ask for, unless its handle is taken.
// takenLater is taken by the time CreateGroup runs, as if someone else took
// it while the creator was signing in.
type fakeCreator struct {
	// exists is set if testGroup is there before anyone creates it.
	exists bool
	// cannotStart, if set, is how sending the creator to sign in fails.
	cannotStart error
	// meanwhile, if set, runs while a group is being created, and whileChecking
	// while a handle is looked up.
	meanwhile, whileChecking func()
	// signsInAs, if set, is the account the creator signs in with instead of
	// the one they named.
	signsInAs syntax.DID
	// createErr, if set, is how creating a group fails.
	createErr error
	// deadline is when the last creation had to be done.
	deadline   time.Time
	taken      string
	takenLater string
	mu         sync.Mutex // guards created
	created    []atgrp.CreateGroupInput
}

func (f *fakeCreator) hasCreated() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.created) > 0
}

func (f *fakeCreator) GroupHandleAvailable(_ context.Context, handle string) (bool, error) {
	if run := f.whileChecking; run != nil {
		f.whileChecking = nil
		run()
	}
	return handle != f.taken, nil
}

func (f *fakeCreator) CreateGroup(
	ctx context.Context, in atgrp.CreateGroupInput,
) (syntax.DID, error) {
	f.deadline, _ = ctx.Deadline()
	if run := f.meanwhile; run != nil {
		f.meanwhile = nil
		run()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if f.createErr != nil {
		return "", f.createErr
	}
	if in.Handle == f.taken || in.Handle == f.takenLater {
		return "", hive.ErrNotCreated
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, in)
	return testGroup, nil
}

func (f *fakeCreator) IsGroup(_ context.Context, did syntax.DID) (bool, error) {
	return did == testGroup && (f.exists || f.hasCreated()), nil
}

func (f *fakeCreator) IsMember(_ context.Context, _, actor syntax.DID) (bool, error) {
	return actor == testCreator && f.hasCreated(), nil
}

func (*fakeCreator) AllowsCredential(
	context.Context, syntax.DID, syntax.DID, string, string, scope.CredentialAction,
) (bool, error) {
	return false, nil
}

func (*fakeCreator) About(context.Context, syntax.DID) (atgrp_api.OrgAtgrpAbout, error) {
	return atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"}, nil
}

func (f *fakeCreator) AuthorizeGroupScopes(
	_ context.Context, _, actor syntax.DID, requested []string,
) ([]string, error) {
	if actor != testCreator {
		return nil, nil
	}
	return requested, nil
}

func (*fakeCreator) RecordAppAccess(context.Context, syntax.DID, string, []string) error {
	return nil
}

func (*fakeCreator) HasAppAccess(context.Context, syntax.DID, string) (bool, error) {
	return false, nil
}

// createGroupRun is how a prompt=create authorization request ended.
type createGroupRun struct {
	status int
	body   string
	// token is the access token the client got, if any.
	token  string
	server *testPear
	// prefilled is the creator the create-group page was told to prefill,
	// and prefillFixed whether it may change it.
	prefilled    string
	prefillFixed bool
	// sentBack is the field errors the create-group page showed when pear
	// sent the browser back to it, if it did.
	sentBack map[string]string
	// groupsAtSignIn is how many groups existed when the creator was sent to
	// sign in, if they were.
	groupsAtSignIn int
	signedIn       bool
	// people is who the browser ends up signed in as.
	people []syntax.DID
}

// signInRecorder notes how many groups existed when a sign-in started.
type signInRecorder struct {
	*login_testutil.PassthroughProvider
	creator *fakeCreator
	run     *createGroupRun
}

func (p signInRecorder) Authorize(
	ctx context.Context, loginHint string,
) (string, string, string, error) {
	p.run.signedIn = true
	p.run.groupsAtSignIn = len(p.creator.created)
	if p.creator.cannotStart != nil {
		return "", "", "", p.creator.cannotStart
	}
	p.LoginID = p.creator.signsInAs.String()
	return p.PassthroughProvider.Authorize(ctx, loginHint)
}

// runCreateGroup drives an authorization request with prompt=create, and
// loginHint on its authorize URL if not empty, through the create-group
// page, which submits form.
func runCreateGroup(
	t *testing.T, creator *fakeCreator, loginHint string, form url.Values,
) createGroupRun {
	t.Helper()
	pds := login_testutil.NewPassthroughProvider(t)
	run := &createGroupRun{}
	oauthServer := newPear(t, pearSetup{
		logins:  &login.Router{Pds: signInRecorder{pds, creator, run}},
		groups:  creator,
		creator: creator,
	})

	server := newOAuthTestServer(t, oauthServer, nil)
	pds.RedirectURI = server.URL + "/oauth-callback"

	verifier := oauth2.GenerateVerifier()
	config := &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL:  server.URL + "/oauth/authorize",
			TokenURL: server.URL + "/oauth/token",
		},
		Scopes: []string{"atproto"},
	}
	client := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			require.NoError(t, json.NewEncoder(w).Encode(&oauth.ClientMetadata{
				ClientID:                "http://" + r.Host + "/client-metadata.json",
				RedirectURIs:            []string{"http://" + r.Host + "/oauth-callback"},
				ResponseTypes:           []string{"code"},
				GrantTypes:              []string{"authorization_code", "refresh_token"},
				Scope:                   "atproto",
				TokenEndpointAuthMethod: "none",
				DPoPBoundAccessTokens:   true,
			}))
		case "/oauth-callback":
			ctx := context.WithValue(r.Context(), oauth2.HTTPClient, server.Client())
			tok, err := config.Exchange(
				ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(verifier),
			)
			require.NoError(t, err)
			run.token = tok.AccessToken
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(client.Close)
	config.ClientID = client.URL + "/client-metadata.json"
	config.RedirectURL = client.URL + "/oauth-callback"

	authURL := config.AuthCodeURL("test-state", oauth2.S256ChallengeOption(verifier)) +
		"&prompt=create"
	if loginHint != "" {
		authURL += "&login_hint=" + url.QueryEscape(loginHint)
	}
	// The pear-pages create-group page: show the client and prefill, then
	// submit the form. pear either sends the creator off to sign in, or the
	// form back with what to fix.
	b := newTestBrowser(t, server)
	landed := b.get(authURL)
	require.Equal(t, createGroupPath, landed.url.Path, landed.body)
	page := b.visit(landed.url.String()).AssertInertia("authorize/create-group")
	run.prefilled = page.Prop[string]("creator")
	run.prefillFixed = page.Prop[bool]("creatorFixed")
	form.Set("request", page.Prop[string]("request"))
	submitted := b.inertiaPost(createGroupPath, form)
	switch submitted.status {
	case http.StatusFound:
		landed = b.get(submitted.header.Get("Location"))
	case http.StatusConflict:
		landed = b.get(submitted.header.Get("X-Inertia-Location"))
		if landed.url.Path == consentPath {
			landed = b.post(consentPath, consentFields(b, requestOf(t, landed.url)))
		}
	default:
		t.Fatalf("create-group form got %d: %s", submitted.status, submitted.body)
	}
	if landed.url.Path == createGroupPath {
		// The errors are flashed, so they are on this page load only.
		run.sentBack = landed.res.Prop[map[string]string]("errors")
	}
	run.status = landed.status
	run.body = landed.body
	run.server = oauthServer
	// The chooser lists who is signed in; with nobody it redirects instead.
	if b.step(server.URL+signin.ChoosePath).status == http.StatusOK {
		for _, a := range b.visit(signin.ChoosePath).Prop[[]chooserAccount]("accounts") {
			run.people = append(run.people, a.DID)
		}
	}
	return *run
}

func TestOAuthServerCreatesGroupForPromptCreate(t *testing.T) {
	form := url.Values{
		"creator":     {"alice.example.com"},
		"handle":      {"Gardeners"},
		"displayName": {"Gardeners"},
		"description": {"We grow things"},
	}

	t.Run("creates the group and authorizes the client as it", func(t *testing.T) {
		creator := &fakeCreator{}
		run := runCreateGroup(t, creator, "", form)
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.Empty(t, run.prefilled)
		require.Equal(t, []atgrp.CreateGroupInput{{
			Handle:  "gardeners",
			Creator: testCreator,
			About: atgrp_api.OrgAtgrpAbout{
				DisplayName: "Gardeners", Description: "We grow things",
			},
		}}, creator.created)
		require.NotEmpty(t, run.token)
		// The creator is who signed in, never the group.
		require.Equal(t, []syntax.DID{testCreator}, run.people)
		credential, ok, err := run.server.ValidateRaw(t.Context(), run.token)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, testGroup, credential.Subject)
		require.Contains(t, credential.Scopes, "atproto")

		// The token is the group's, and names the member who authorized it.
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		r.Header.Set("Authorization", "Bearer "+run.token)
		caller, err := run.server.Authenticate(r)
		require.NoError(t, err)
		session, ok := caller.AsGroupSession()
		require.True(t, ok)
		require.Equal(t, testGroup, session.Group)
		require.Equal(t, testCreator, session.Authorizer)
		subject, ok := caller.Subject()
		require.True(t, ok)
		require.Equal(t, testGroup, subject)
	})

	t.Run("creates the group only after the creator signs in", func(t *testing.T) {
		creator := &fakeCreator{}
		run := runCreateGroup(t, creator, "", form)
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.True(t, run.signedIn)
		require.Zero(t, run.groupsAtSignIn)
		require.Len(t, creator.created, 1)
	})

	t.Run("refuses a creator who signs in with another account", func(t *testing.T) {
		creator := &fakeCreator{signsInAs: "did:plc:someoneelse"}
		run := runCreateGroup(t, creator, "", form)
		require.Equal(t, http.StatusUnauthorized, run.status, run.body)
		require.Contains(t, run.body, "signed in with a different account")
		require.Empty(t, creator.created)
		require.Empty(t, run.people)
	})

	t.Run("sends a taken handle back to the form before sign-in", func(t *testing.T) {
		creator := &fakeCreator{taken: "gardeners"}
		run := runCreateGroup(t, creator, "", form)
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.False(t, run.signedIn)
		require.Empty(t, run.token)
		require.Empty(t, creator.created)
		require.Equal(t, map[string]string{"handle": errHandleTaken}, run.sentBack)
	})

	t.Run("sends a handle taken during sign-in back to the form", func(t *testing.T) {
		creator := &fakeCreator{takenLater: "gardeners"}
		run := runCreateGroup(t, creator, "", form)
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.True(t, run.signedIn)
		require.Empty(t, run.token)
		require.Empty(t, creator.created)
		require.Equal(t, map[string]string{"handle": errHandleTaken}, run.sentBack)
		// No group was made, but the creator did sign in.
		require.Equal(t, []syntax.DID{testCreator}, run.people)
	})

	t.Run("sends an invalid handle back to the form", func(t *testing.T) {
		bad := url.Values{"creator": {"alice.example.com"}, "handle": {"a.b"}, "displayName": {"X"}}
		creator := &fakeCreator{}
		run := runCreateGroup(t, creator, "", bad)
		require.False(t, run.signedIn)
		require.Empty(t, run.token)
		require.Empty(t, creator.created)
		require.Equal(t, map[string]string{"handle": errHandleInvalid}, run.sentBack)
	})

	t.Run("sends an unknown creator back to the form", func(t *testing.T) {
		bad := url.Values{
			"creator":     {"not a handle"},
			"handle":      {"gardeners"},
			"displayName": {"X"},
		}
		creator := &fakeCreator{}
		run := runCreateGroup(t, creator, "", bad)
		require.False(t, run.signedIn)
		require.Empty(t, creator.created)
		require.Equal(t, map[string]string{
			"creator": signin.MsgAccountNotFound,
		}, run.sentBack)
	})

	t.Run("sends a group as the creator back to the form before sign-in", func(t *testing.T) {
		bad := url.Values{
			"creator":     {testGroup.String()},
			"handle":      {"gardeners"},
			"displayName": {"Gardeners"},
		}
		creator := &fakeCreator{exists: true}
		run := runCreateGroup(t, creator, "", bad)
		require.False(t, run.signedIn)
		require.Empty(t, run.people)
		require.Empty(t, creator.created)
		require.Equal(t, map[string]string{
			"creator": "Sign in as a person, not an organization.",
		}, run.sentBack)
	})

	t.Run("sends the form back when the provider can't start", func(t *testing.T) {
		creator := &fakeCreator{cannotStart: errors.New("provider is down")}
		run := runCreateGroup(t, creator, "", form)
		require.Empty(t, run.people)
		require.Empty(t, creator.created)
		require.Equal(t, map[string]string{"creator": msgCannotStart}, run.sentBack)
	})

	t.Run("prefills the creator the client hinted, by handle", func(t *testing.T) {
		creator := &fakeCreator{}
		run := runCreateGroup(t, creator, testCreator.String(), form)
		require.Equal(t, http.StatusOK, run.status, run.body)
		// The dummy directory gives every DID this handle.
		require.Equal(t, "example.handle.com", run.prefilled)
		require.True(t, run.prefillFixed)
		require.Len(t, creator.created, 1)
	})

	t.Run("signs in the hinted creator whatever the form says", func(t *testing.T) {
		creator := &fakeCreator{}
		other := url.Values{
			"creator": {"not a handle"}, "handle": {"gardeners"}, "displayName": {"Gardeners"},
		}
		run := runCreateGroup(t, creator, testCreator.String(), other)
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.Empty(t, run.sentBack)
		require.Len(t, creator.created, 1)
		require.Equal(t, testCreator, creator.created[0].Creator)
	})

	t.Run("ignores a hint that is no handle or DID", func(t *testing.T) {
		creator := &fakeCreator{}
		run := runCreateGroup(t, creator, "not a handle", form)
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.Empty(t, run.prefilled)
		require.False(t, run.prefillFixed)
	})
}

func TestAsksToCreate(t *testing.T) {
	s := &Service{groupCreator: &fakeCreator{}}
	prompts := map[string]bool{"create": true, "login create": true, "login": false}
	for prompt, want := range prompts {
		i := interaction{Door: oauthserver.ATProto, Form: url.Values{"prompt": {prompt}}}
		require.Equal(t, want, s.asksToCreate(i), prompt)
		i.Door = oauthserver.MCP
		require.False(t, s.asksToCreate(i), "the MCP door knows no prompt")
	}
}

func TestNamedBy(t *testing.T) {
	s := &Service{
		directory: namedDirectory{pdsoauth.NewDummyDirectory("http://pds.url"), new(bool)},
		groups:    fakeGroups{},
	}
	for hint, want := range map[string]named{
		"":                   {},
		"not a handle":       {},
		"alice@example.com":  {}, // an email could mint an account
		unknownHandle:        {},
		handleA.String():     {Display: handleA.String(), DID: didA, Fixed: true},
		didA.String():        {Display: handleA.String(), DID: didA, Fixed: true},
		handleGroup.String(): {Display: handleGroup.String(), DID: testGroup},
	} {
		require.Equal(t, want, s.namedBy(t.Context(), hint), hint)
	}

	// Unresolved now, but a DID still names one account.
	*s.directory.(namedDirectory).down = true
	require.Equal(t, named{Display: didA.String(), DID: didA, Fixed: true},
		s.namedBy(t.Context(), didA.String()))
}

// A hint naming the group itself says nothing about who signs in for it.
func TestSignerIsNotTheGroup(t *testing.T) {
	alice := named{Display: handleA.String(), DID: didA, Fixed: true}
	group := named{Display: handleGroup.String(), DID: testGroup}
	require.Equal(t, alice, interaction{Account: testGroup, Named: alice}.signer())
	require.Empty(t, interaction{Account: testGroup, Named: group}.signer())
	require.Equal(t, group, interaction{Named: group}.signer(), "shown on the create-group page")
}

func TestGroupIsCreatedOnce(t *testing.T) {
	// start returns a browser whose creator just signed in, and the page that
	// creates the group.
	start := func(t *testing.T, creator *fakeCreator) (
		b *testBrowser, hook *storeHook, request, resume string,
	) {
		t.Helper()
		kv, hook := newHookedStore(t)
		b, request, provider := startGroupCreateOn(t, creator, pearSetup{kv: kv})
		callback := redirectOf(t, b.step(provider)).String()
		return b, hook, request, redirectOf(t, b.step(callback)).String()
	}
	// loadAgain makes a second load of resume run while the first creates the
	// group, and wait for it.
	loadAgain := func(
		t *testing.T, b *testBrowser, hook *storeHook, creator *fakeCreator, req *http.Request,
		then func(second <-chan landing),
	) <-chan landing {
		t.Helper()
		second := make(chan landing, 1)
		creator.meanwhile = func() {
			waiting := make(chan struct{})
			hook.once("Get", groupNamespace, func() { close(waiting) })
			go func() { second <- b.do(req, false) }()
			receive(t, waiting)
			then(second)
		}
		return second
	}

	for name, tabCloses := range map[string]bool{
		"two loads at once": false, "the first of two loads gives up": true,
	} {
		t.Run(name, func(t *testing.T) {
			creator := &fakeCreator{}
			b, hook, request, resume := start(t, creator)
			ctx, closeTab := context.WithCancel(t.Context())
			defer closeTab()
			second := loadAgain(
				t, b, hook, creator, b.newRequest(http.MethodGet, resume, nil),
				func(<-chan landing) {
					if tabCloses {
						closeTab()
					}
				},
			)

			first := b.do(b.newRequest(http.MethodGet, resume, nil).WithContext(ctx), false)

			consent := pagePath(consentPath, request)
			require.Equal(t, consent, redirectOf(t, receive(t, second)).String())
			if !tabCloses {
				require.Equal(t, consent, redirectOf(t, first).String())
			}
			requireAtConsent(t, b, resume, request)
			require.Len(t, creator.created, 1)
		})
	}

	t.Run("a load that waits stops with its tab", func(t *testing.T) {
		creator := &fakeCreator{}
		b, hook, request, resume := start(t, creator)
		ctx, closeTab := context.WithCancel(t.Context())
		loadAgain(
			t, b, hook, creator, b.newRequest(http.MethodGet, resume, nil).WithContext(ctx),
			func(second <-chan landing) {
				closeTab()
				receive(t, second)
			},
		)
		requireAtConsent(t, b, resume, request)
		require.Len(t, creator.created, 1)
	})

	t.Run("the tab closes as the load starts to create it", func(t *testing.T) {
		creator := &fakeCreator{}
		b, hook, request, resume := start(t, creator)
		ctx, closeTab := context.WithCancel(t.Context())
		hook.once("PutIfAbsent", groupClaimNamespace, closeTab)

		b.do(b.newRequest(http.MethodGet, resume, nil).WithContext(ctx), false)

		require.Error(t, ctx.Err())
		require.True(t, creator.hasCreated())
		requireAtConsent(t, b, resume, request)
		require.Len(t, creator.created, 1)
	})

	t.Run("creating ends before another load may try", func(t *testing.T) {
		creator := &fakeCreator{}
		b, _, request, resume := start(t, creator)
		began := time.Now()

		requireAtConsent(t, b, resume, request)

		require.NotZero(t, creator.deadline)
		require.Less(t, creator.deadline.Sub(began), groupClaimTTL)
	})

	t.Run("a late failure doesn't forget the group", func(t *testing.T) {
		creator := &fakeCreator{}
		b, hook, request, resume := start(t, creator)
		creator.meanwhile = func() {
			// The claim runs out, and another load creates the group.
			claims := hook.store.Namespace(groupClaimNamespace)
			require.NoError(t, claims.Delete(t.Context(), request))
			require.Equal(t, pagePath(consentPath, request), redirectOf(t, b.step(resume)).String())
			creator.takenLater = "gardeners"
		}
		b.step(resume)

		again := submitGroup(b, request, "growers")

		requireAtConsent(t, b, redirectOf(t, again).String(), request)
		require.Len(t, creator.created, 1)
	})

	t.Run("the form sent again goes on with the first group", func(t *testing.T) {
		creator := &fakeCreator{}
		b, _, request, resume := start(t, creator)
		requireAtConsent(t, b, resume, request)

		again := submitGroup(b, request, "growers")

		requireAtConsent(t, b, redirectOf(t, again).String(), request)
		require.Len(t, creator.created, 1)
		// Nor does the page ask for another.
		requireAtConsent(t, b, pagePath(createGroupPath, request), request)
	})

	// The form's own write then puts the request back to before the group.
	t.Run("the form sent while the group is created", func(t *testing.T) {
		creator := &fakeCreator{}
		b, _, request, resume := start(t, creator)
		creator.whileChecking = func() { requireAtConsent(t, b, resume, request) }

		again := submitGroup(b, request, "growers")

		requireAtConsent(t, b, redirectOf(t, again).String(), request)
		require.Len(t, creator.created, 1)
		require.Equal(t, "gardeners", creator.created[0].Handle)
	})
}

// A group that was created isn't lost because the request couldn't be saved.
func TestGroupOutlastsAFailedSave(t *testing.T) {
	creator := &fakeCreator{}
	f := newBrowserFixtureWith(t, pearSetup{groups: creator, creator: creator})
	b := newTestBrowser(t, f.srv)
	form := b.get(unpushedURL(t, f.newFlow("client-state"), url.Values{
		"login_hint": {""}, "prompt": {"create"},
	}))
	request := requestOf(t, form.url)
	provider := submitGroup(b, request, "gardeners").header.Get("X-Inertia-Location")
	interactions := f.o.authorize.interactions
	working := interactions.kv
	creator.meanwhile = func() { interactions.kv = readOnlyStore{working} }
	failed := b.get(provider)
	require.Equal(t, http.StatusInternalServerError, failed.status, failed.body)

	interactions.kv = working

	requireAtConsent(t, b, pagePath(resumePath, request), request)
	require.Len(t, creator.created, 1)
}

func TestTakenHandleKeepsTheSignIn(t *testing.T) {
	creator := &fakeCreator{takenLater: "gardeners"}
	b, request, provider := startGroupCreate(t, creator)
	form := b.get(provider)
	require.Equal(t, pagePath(createGroupPath, request), form.url.RequestURI(), form.body)
	form.res.AssertProp("errors", map[string]string{"handle": errHandleTaken})

	again := submitGroup(b, request, "growers")

	requireAtConsent(t, b, redirectOf(t, again).String(), request)
	require.Len(t, creator.created, 1)
	require.Equal(t, "growers", creator.created[0].Handle)
}

// A failure that isn't about the form can be tried again.
func TestGroupCreationCanBeRetried(t *testing.T) {
	creator := &fakeCreator{createErr: errors.New("database is down")}
	kv := keyval_testutil.New(t)
	b, request, provider := startGroupCreateOn(t, creator, pearSetup{kv: kv})
	failed := b.get(provider)
	require.Equal(t, http.StatusInternalServerError, failed.status, failed.body)
	// At once, rather than when the claim runs out.
	require.False(t, newInteractionStore(kv).creations.taken(t.Context(), request))

	creator.createErr = nil

	requireAtConsent(t, b, pagePath(resumePath, request), request)
	require.Len(t, creator.created, 1)
}

func TestGroupNamedAsCreatorCanBeCorrected(t *testing.T) {
	creator := &fakeCreator{exists: true}
	f := newBrowserFixtureWith(t, pearSetup{groups: creator, creator: creator})
	b := newTestBrowser(t, f.srv)
	page := b.get(unpushedURL(t, f.newFlow("client-state"), url.Values{
		"login_hint": {testGroup.String()}, "prompt": {"create"},
	}))
	require.Equal(t, createGroupPath, page.url.Path, page.body)
	b.visit(page.url.String()).
		AssertProp("redirectTarget", "127.0.0.1").
		AssertProp("creator", "example.handle.com").
		AssertProp("creatorFixed", false)

	request := requestOf(t, page.url)
	res := submitGroup(b, request, "gardeners")

	requireAtConsent(t, b, res.header.Get("X-Inertia-Location"), request)
	require.Equal(t, testCreator, creator.created[0].Creator)
}

func TestCreateRequestHasNoAccountPage(t *testing.T) {
	creator := &fakeCreator{}
	f := newBrowserFixtureWith(t, pearSetup{groups: creator, creator: creator})
	create := url.Values{"login_hint": {""}, "prompt": {"create"}}

	b := newTestBrowser(t, f.srv)
	page := b.get(unpushedURL(t, f.newFlow("client-state"), create))
	require.Equal(t, createGroupPath, page.url.Path, page.body)
	request := requestOf(t, page.url)
	requireExpired(t, inertiaGet(b, pagePath(accountPath, request)))
	requireExpired(t, submitAccount(b, request, testPerson))
	require.Equal(t, createGroupPath, redirectOf(t, b.step(pagePath(resumePath, request))).Path)

	t.Run("prompt means nothing at the MCP door", func(t *testing.T) {
		request := openAccountPage(t, b, f.atMCPDoor(f.registerApp(t)), create)
		requireExpired(t, inertiaGet(b, pagePath(createGroupPath, request)))
		requireExpired(t, submitGroup(b, request, "gardeners"))
	})
}

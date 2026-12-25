package oauthserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"golang.org/x/oauth2"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/hive"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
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
	// meanwhile, if set, runs while a group is being created.
	meanwhile func()
	// signsInAs, if set, is the account the creator signs in with instead of
	// the one they named.
	signsInAs  syntax.DID
	taken      string
	takenLater string
	created    []atgrp.CreateGroupInput
}

func (f *fakeCreator) GroupHandleAvailable(_ context.Context, handle string) (bool, error) {
	return handle != f.taken, nil
}

func (f *fakeCreator) CreateGroup(
	ctx context.Context, in atgrp.CreateGroupInput,
) (syntax.DID, error) {
	if f.meanwhile != nil {
		f.meanwhile()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if in.Handle == f.taken || in.Handle == f.takenLater {
		return "", hive.ErrNotCreated
	}
	f.created = append(f.created, in)
	return testGroup, nil
}

func (f *fakeCreator) IsGroup(_ context.Context, did syntax.DID) (bool, error) {
	return did == testGroup && (f.exists || len(f.created) > 0), nil
}

func (f *fakeCreator) IsMember(_ context.Context, _, actor syntax.DID) (bool, error) {
	return actor == testCreator && len(f.created) > 0, nil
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
	server *OAuthServer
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
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	key, err := encrypt.ParseKey(secret)
	require.NoError(t, err)
	pds := login_testutil.NewPassthroughProvider(t)
	run := &createGroupRun{}
	oauthServer, err := NewOAuthServer(
		key,
		&login.Router{Pds: signInRecorder{pds, creator, run}},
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
	page := b.visit(landed.url.String()).AssertInertia("login/create-group")
	run.prefilled = page.Prop[string]("creator")
	run.prefillFixed = page.Prop[bool]("creatorFixed")
	form.Set("request", page.Prop[string]("request"))
	submitted := b.inertiaPost("/oauth/create-group", form)
	switch submitted.status {
	case http.StatusFound:
		landed = b.get(submitted.header.Get("Location"))
	case http.StatusConflict:
		landed = b.get(submitted.header.Get("X-Inertia-Location"))
		if landed.url.Path == consentPath {
			landed = b.post("/oauth/consent", url.Values{"request": {requestOf(t, landed.url)}})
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
	prompts := map[string]bool{"create": true, "login create": true, "login": false}
	for prompt, want := range prompts {
		r := fosite.NewAuthorizeRequest()
		r.Form = url.Values{"prompt": {prompt}}
		require.Equal(t, want, asksToCreate(r), prompt)
	}
}

func TestSignInHintForGroupSignIn(t *testing.T) {
	dir := pdsoauth.NewDummyDirectory("http://pds.url")
	signins, err := signin.New(
		nil, dir, nil, nil, keyval_testutil.New(t), noop.Meter{}, time.Now,
	)
	require.NoError(t, err)
	o := &OAuthServer{directory: dir, signin: signins}
	requester := fosite.NewAuthorizeRequest()
	hintFor := func(loginHint string) signInHint {
		r := httptest.NewRequest(
			http.MethodGet, "/oauth/authorize?login_hint="+url.QueryEscape(loginHint), http.NoBody,
		)
		return o.signInHintFor(r, requester, testGroup)
	}

	// The app connecting a group names the member signing in for it.
	require.Equal(t, signInHint{
		Display: "example.handle.com", DID: testCreator,
	}, hintFor(testCreator.String()))
	// A hint naming the group itself says nothing about the member.
	require.Equal(t, signInHint{}, hintFor(testGroup.String()))
	require.Equal(t, signInHint{}, hintFor(""))
}

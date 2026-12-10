package oauthserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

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
	"github.com/habitat-network/habitat/internal/usersession"
)

// The dummy directory resolves every handle to this DID.
const testCreator = syntax.DID("did:web:example.did.com")

// fakeCreator creates testGroup with its creator as the one member, who
// holds whatever they ask for, unless its handle is taken.
// takenLater is taken by the time CreateGroup runs, as if someone else took
// it while the creator was signing in.
type fakeCreator struct {
	taken      string
	takenLater string
	created    []atgrp.CreateGroupInput
}

func (f *fakeCreator) GroupHandleAvailable(_ context.Context, handle string) (bool, error) {
	return handle != f.taken, nil
}

func (f *fakeCreator) CreateGroup(
	_ context.Context, in atgrp.CreateGroupInput,
) (syntax.DID, error) {
	if in.Handle == f.taken || in.Handle == f.takenLater {
		return "", hive.ErrNotCreated
	}
	f.created = append(f.created, in)
	return testGroup, nil
}

func (f *fakeCreator) IsGroup(_ context.Context, did syntax.DID) (bool, error) {
	return did == testGroup && len(f.created) > 0, nil
}

func (f *fakeCreator) IsMember(_ context.Context, _, actor syntax.DID) (bool, error) {
	return actor == testCreator && len(f.created) > 0, nil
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
	// sentBack is the create-group page pear sent the browser back to, if
	// it did.
	sentBack *createGroupPage
	// groupsAtSignIn is how many groups existed when the creator was sent to
	// sign in, if they were.
	groupsAtSignIn int
	signedIn       bool
	// sessionCookie is the habitat_session cookie the browser ended with,
	// if any.
	sessionCookie *http.Cookie
}

// createGroupPage is what GET /oauth/create-group describes.
type createGroupPage struct {
	Creator      string
	CreatorFixed bool
	Form         map[string]string
	Error        *formError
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
	return p.PassthroughProvider.Authorize(ctx, loginHint)
}

// runCreateGroup drives an authorization request with prompt=create, and
// loginHint on its authorize URL if not empty, through the create-group
// page, which submits form. Each of adjust is applied to the OAuthServer
// before the request starts.
func runCreateGroup(
	t *testing.T,
	creator *fakeCreator,
	loginHint string,
	form url.Values,
	adjust ...func(*OAuthServer),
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
		"",
		usersession.New(keyval_testutil.New(t)),
	)
	require.NoError(t, err)
	for _, f := range adjust {
		f(oauthServer)
	}

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/authorize":
			oauthServer.HandleAuthorize(w, r)
		case "/oauth-callback":
			oauthServer.HandleCallback(w, r)
		case "/oauth/token":
			oauthServer.HandleToken(w, r)
		case createGroupPath:
			// The pear-pages create-group page: describe the client, then
			// submit the form, unless pear sent the page back with an error.
			get := httptest.NewRequest(http.MethodGet, "/oauth/create-group", http.NoBody)
			get.AddCookie(r.Cookies()[0])
			rec := httptest.NewRecorder()
			oauthServer.HandleCreateGroup(rec, get)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var described createGroupPage
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &described))
			if described.Error != nil {
				run.sentBack = &described
				w.WriteHeader(http.StatusOK)
				return
			}
			run.prefilled = described.Creator
			run.prefillFixed = described.CreatorFixed
			post := httptest.NewRequest(
				http.MethodPost, "/oauth/create-group", strings.NewReader(form.Encode()),
			)
			post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			post.AddCookie(r.Cookies()[0])
			oauthServer.HandleCreateGroup(w, post)
		case consentPath:
			post := httptest.NewRequest(http.MethodPost, "/oauth/consent", http.NoBody)
			post.AddCookie(r.Cookies()[0])
			oauthServer.HandleConsent(w, post)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	server.Client().Jar = jar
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
				ClientID:      "http://" + r.Host + "/client-metadata.json",
				RedirectURIs:  []string{"http://" + r.Host + "/oauth-callback"},
				ResponseTypes: []string{"code"},
				GrantTypes:    []string{"authorization_code", "refresh_token"},
				Scope:         "atproto",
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
	res, err := server.Client().Get(authURL)
	require.NoError(t, err)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	run.status = res.StatusCode
	run.body = string(body)
	run.server = oauthServer
	run.sessionCookie = jarSession(t, server.Client(), server.URL)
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
		credential, ok, err := run.server.ValidateRaw(t.Context(), run.token, "atproto")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, testGroup, credential.Subject)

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

		// The browser's pear session is the creator's, not the new group's.
		require.NotNil(t, run.sessionCookie)
		userSession, ok := readSession(t, run.server, run.sessionCookie.Value)
		require.True(t, ok)
		require.Equal(t, testCreator, userSession.DID)
	})

	t.Run("creates the group without a session when one can't start", func(t *testing.T) {
		creator := &fakeCreator{}
		run := runCreateGroup(t, creator, "", form, func(o *OAuthServer) {
			o.userSessions = failingStart{UserSessions: o.userSessions}
		})
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.Len(t, creator.created, 1)
		require.NotEmpty(t, run.token, "the client should still get its token")
		require.Nil(t, run.sessionCookie)
	})

	t.Run("creates the group only after the creator signs in", func(t *testing.T) {
		creator := &fakeCreator{}
		run := runCreateGroup(t, creator, "", form)
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.True(t, run.signedIn)
		require.Zero(t, run.groupsAtSignIn)
		require.Len(t, creator.created, 1)
	})

	t.Run("sends a taken handle back to the form before sign-in", func(t *testing.T) {
		creator := &fakeCreator{taken: "gardeners"}
		run := runCreateGroup(t, creator, "", form)
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.False(t, run.signedIn)
		require.Empty(t, run.token)
		require.Empty(t, creator.created)
		require.NotNil(t, run.sentBack)
		require.Equal(t, errHandleTaken, run.sentBack.Error)
		// What they entered is still there to fix.
		require.Equal(t, map[string]string{
			"displayName": "Gardeners",
			"handle":      "gardeners",
			"description": "We grow things",
			"creator":     "alice.example.com",
		}, run.sentBack.Form)
	})

	t.Run("sends a handle taken during sign-in back to the form", func(t *testing.T) {
		creator := &fakeCreator{takenLater: "gardeners"}
		run := runCreateGroup(t, creator, "", form)
		require.Equal(t, http.StatusOK, run.status, run.body)
		require.True(t, run.signedIn)
		require.Empty(t, run.token)
		require.Empty(t, creator.created)
		require.NotNil(t, run.sentBack)
		require.Equal(t, errHandleTaken, run.sentBack.Error)
		require.Equal(t, "gardeners", run.sentBack.Form["handle"])
	})

	t.Run("sends an invalid handle back to the form", func(t *testing.T) {
		bad := url.Values{"creator": {"alice.example.com"}, "handle": {"a.b"}, "displayName": {"X"}}
		creator := &fakeCreator{}
		run := runCreateGroup(t, creator, "", bad)
		require.False(t, run.signedIn)
		require.Empty(t, run.token)
		require.Empty(t, creator.created)
		require.NotNil(t, run.sentBack)
		require.Equal(t, "handle", run.sentBack.Error.Field)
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
		require.NotNil(t, run.sentBack)
		require.Equal(t, "creator", run.sentBack.Error.Field)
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
		require.Nil(t, run.sentBack)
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
	o := &OAuthServer{
		directory: pdsoauth.NewDummyDirectory("http://pds.url"),
		loginHint: &loginHintCookie{},
	}
	requester := fosite.NewAuthorizeRequest()
	hintFor := func(loginHint string) signInHint {
		r := httptest.NewRequest(
			http.MethodGet, "/oauth/authorize?login_hint="+url.QueryEscape(loginHint), http.NoBody,
		)
		return o.signInHintFor(r, requester, testGroup)
	}

	// The app connecting a group names the member signing in for it.
	require.Equal(t, signInHint{
		Display: "example.handle.com", DID: testCreator, Fixed: true,
	}, hintFor(testCreator.String()))
	// A hint naming the group itself says nothing about the member.
	require.Equal(t, signInHint{}, hintFor(testGroup.String()))
	require.Equal(t, signInHint{}, hintFor(""))
}

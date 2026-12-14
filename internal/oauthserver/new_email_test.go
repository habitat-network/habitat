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
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"golang.org/x/oauth2"

	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
)

// newDID is also who fakeCreator takes as a group's member.
const newDID = testCreator

// signInEmails is an email resolver for acme.com, where emails get newDID by
// signing in.
type signInEmails struct {
	store       *emaildomain.Store
	provisioned int
}

func (e *signInEmails) ResolveEmailIdentity(
	ctx context.Context, email emaildomain.Email,
) (*identity.Identity, error) {
	did, ok, err := e.store.GetDID(ctx, email)
	switch {
	case err != nil:
		return nil, err
	case ok:
		return &identity.Identity{DID: did}, nil
	case email.Domain() == "acme.com":
		return nil, emaildomain.ErrNotProvisioned
	}
	return nil, identity.ErrDIDNotFound
}

func (e *signInEmails) ProvisionSignedIn(
	ctx context.Context, email emaildomain.Email,
) (*identity.Identity, error) {
	e.provisioned++
	if err := e.store.Provision(ctx, email, "", newDID); err != nil {
		return nil, err
	}
	return &identity.Identity{DID: newDID}, nil
}

// hintRecorder notes the login hint a sign-in gave the provider.
type hintRecorder struct {
	*login_testutil.PassthroughProvider
	hint *string
}

func (p hintRecorder) Authorize(
	ctx context.Context, loginHint string,
) (string, string, string, error) {
	*p.hint = loginHint
	return p.PassthroughProvider.Authorize(ctx, loginHint)
}

// newEmailRun varies runNewEmail.
type newEmailRun struct {
	// hint names the person on the authorize URL, or if push is set in a
	// pushed request.
	hint string
	push bool
	// urlHint is put on the authorize URL of a pushed request.
	urlHint string
	// page is what they enter on the disambiguation page.
	page string
	// signInAs is the Google account used, when not the one named.
	signInAs string
	// existing gives alice@acme.com its identity beforehand.
	existing bool
	// creator, if set, makes this a sign-in to create a group.
	creator *fakeCreator
}

type newEmailResult struct {
	status      int
	body        string
	subject     syntax.DID
	authorizer  syntax.DID
	provisioned int
	// googleHint is the email Google was given.
	googleHint string
}

// runNewEmail drives a whole authorization, until the client has a token.
func runNewEmail(t *testing.T, in newEmailRun) newEmailResult {
	t.Helper()
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	key, err := encrypt.ParseKey(secret)
	require.NoError(t, err)
	db := dbtestutil.NewDB(t, Models(), emaildomain.Models())
	store, err := emaildomain.NewStore(db)
	require.NoError(t, err)
	require.NoError(t, store.CreateDomainMapping(
		t.Context(), "acme.com", "did:web:acme.example.com", emaildomain.LoginMethodGoogle,
	))
	if in.existing {
		require.NoError(t, store.Provision(t.Context(), "alice@acme.com", "", newDID))
	}
	emails := &signInEmails{store: store}
	google := login_testutil.NewPassthroughProvider(t)
	google.LoginID = "alice@acme.com"
	if in.signInAs != "" {
		google.LoginID = in.signInAs
	}
	out := newEmailResult{}
	var groups Groups
	var groupCreator GroupCreator
	if in.creator != nil {
		groups, groupCreator = in.creator, in.creator
	}
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{DID: newDID, Handle: "alice.acme.example.com"})
	o, err := NewOAuthServer(
		key,
		&login.Router{
			Pds:        unusedProvider{t},
			Google:     hintRecorder{google, &out.googleHint},
			EmailStore: store,
			Emails:     emails,
		},
		dir, db, keyval_testutil.New(t), noop.Meter{}, "https://habitat.example",
		NewJWTBearerStore(), groups, groupCreator, emails, "",
	)
	require.NoError(t, err)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/par":
			o.HandlePAR(w, r)
		case "/oauth/authorize":
			o.HandleAuthorize(w, r)
		case "/oauth-callback":
			o.HandleCallback(w, r)
		case "/oauth/token":
			o.HandleToken(w, r)
		case disambiguationPath:
			http.Redirect(
				w, r, "/oauth/authorize?disambiguation="+url.QueryEscape(in.page),
				http.StatusSeeOther,
			)
		case createGroupPath:
			form := url.Values{
				"handle": {"team"}, "displayName": {"Team"}, "creator": {"alice@acme.com"},
			}
			post := httptest.NewRequest(
				http.MethodPost, "/oauth/create-group", strings.NewReader(form.Encode()),
			)
			post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			post.AddCookie(r.Cookies()[0])
			o.HandleCreateGroup(w, post)
		case consentPath:
			post := httptest.NewRequest(http.MethodPost, "/oauth/consent", http.NoBody)
			post.AddCookie(r.Cookies()[0])
			o.HandleConsent(w, post)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	server.Client().Jar, err = cookiejar.New(nil)
	require.NoError(t, err)
	google.RedirectURI = server.URL + "/oauth-callback"

	verifier := oauth2.GenerateVerifier()
	config := &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL: server.URL + "/oauth/authorize", TokenURL: server.URL + "/oauth/token",
		},
		Scopes: []string{"atproto"},
	}
	token := ""
	client := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			_ = json.NewEncoder(w).Encode(&oauth.ClientMetadata{
				ClientID:      "http://" + r.Host + "/client-metadata.json",
				RedirectURIs:  []string{"http://" + r.Host + "/oauth-callback"},
				ResponseTypes: []string{"code"},
				GrantTypes:    []string{"authorization_code", "refresh_token"},
				Scope:         "atproto",
			})
		case "/oauth-callback":
			ctx := context.WithValue(r.Context(), oauth2.HTTPClient, server.Client())
			tok, err := config.Exchange(
				ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(verifier),
			)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			token = tok.AccessToken
		}
	}))
	t.Cleanup(client.Close)
	config.ClientID = client.URL + "/client-metadata.json"
	config.RedirectURL = client.URL + "/oauth-callback"

	authURL, err := url.Parse(
		config.AuthCodeURL("test-state", oauth2.S256ChallengeOption(verifier)),
	)
	require.NoError(t, err)
	query := authURL.Query()
	if in.hint != "" {
		query.Set("login_hint", in.hint)
	}
	if in.creator != nil {
		query.Set("prompt", "create")
	}
	if in.push {
		res, err := server.Client().PostForm(server.URL+"/oauth/par", query)
		require.NoError(t, err)
		var pushed struct {
			RequestURI string `json:"request_uri"`
		}
		require.NoError(t, json.NewDecoder(res.Body).Decode(&pushed))
		require.NoError(t, res.Body.Close())
		require.NotEmpty(t, pushed.RequestURI)
		query = url.Values{"client_id": {config.ClientID}, "request_uri": {pushed.RequestURI}}
		if in.urlHint != "" {
			query.Set("login_hint", in.urlHint)
		}
	}
	authURL.RawQuery = query.Encode()
	res, err := server.Client().Get(authURL.String())
	require.NoError(t, err)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	out.status, out.body, out.provisioned = res.StatusCode, string(body), emails.provisioned
	if token != "" {
		cred, ok, err := o.ValidateRaw(t.Context(), token, "atproto")
		require.NoError(t, err)
		require.True(t, ok)
		out.subject, out.authorizer = cred.Subject, cred.Authorizer
	}
	return out
}

// TestNewEmailSignsIn signs in someone at a mapped domain for the first time,
// however the request names them. They get their identity by doing so.
func TestNewEmailSignsIn(t *testing.T) {
	const alice = "alice@acme.com"
	for name, in := range map[string]newEmailRun{
		"login hint":          {hint: alice},
		"pushed login hint":   {hint: alice, push: true},
		"hint on pushed URL":  {push: true, urlHint: alice},
		"disambiguation page": {page: alice},
		"page over nothing":   {push: true, page: alice},
	} {
		t.Run(name, func(t *testing.T) {
			out := runNewEmail(t, in)
			require.Equal(t, http.StatusOK, out.status, out.body)
			require.Equal(t, newDID, out.subject)
			require.Equal(t, 1, out.provisioned)
			require.Equal(t, alice, out.googleHint)
		})
	}
}

// TestNewEmailWrongAccount names an email its owner isn't here to prove, which
// leaves nothing behind.
func TestNewEmailWrongAccount(t *testing.T) {
	out := runNewEmail(t, newEmailRun{hint: "alice@acme.com", signInAs: "mallory@gmail.com"})
	require.Equal(t, http.StatusUnauthorized, out.status, out.body)
	require.Contains(t, out.body, "sign in with alice@acme.com")
	require.Zero(t, out.provisioned)
	require.Empty(t, out.subject)
}

func TestNewEmailUnmappedDomain(t *testing.T) {
	out := runNewEmail(t, newEmailRun{push: true, urlHint: "sam@gmail.com"})
	require.Equal(t, http.StatusBadRequest, out.status, out.body)
	require.Zero(t, out.provisioned)
	require.Empty(t, out.googleHint)
}

// TestSignInEmailHint tells Google the email of a person who has an identity
// only when the request names them by it.
func TestSignInEmailHint(t *testing.T) {
	const alice = "alice@acme.com"
	for name, tc := range map[string]struct {
		in   newEmailRun
		want string
	}{
		"named by email": {newEmailRun{hint: alice}, alice},
		"named by DID":   {newEmailRun{hint: newDID.String()}, ""},
		"DID pushed, email on URL": {
			newEmailRun{hint: newDID.String(), push: true, urlHint: alice}, alice,
		},
		"DID pushed, another's email on URL": {
			newEmailRun{hint: newDID.String(), push: true, urlHint: "bob@acme.com"}, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc.in.existing = true
			out := runNewEmail(t, tc.in)
			require.Equal(t, http.StatusOK, out.status, out.body)
			require.Equal(t, newDID, out.subject)
			require.Equal(t, tc.want, out.googleHint)
			require.Zero(t, out.provisioned)
		})
	}
}

// TestNewEmailCreatesGroup creates a group as someone who gets their identity
// by signing in to do it.
func TestNewEmailCreatesGroup(t *testing.T) {
	creator := &fakeCreator{}
	out := runNewEmail(t, newEmailRun{creator: creator})
	require.Equal(t, http.StatusOK, out.status, out.body)
	require.Equal(t, 1, out.provisioned)
	require.Len(t, creator.created, 1)
	require.Equal(t, newDID, creator.created[0].Creator)
	require.Equal(t, newDID, out.authorizer)
	require.Equal(t, testGroup, out.subject)
}

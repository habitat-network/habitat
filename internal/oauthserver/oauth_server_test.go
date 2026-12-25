package oauthserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"golang.org/x/oauth2"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/hive"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	login_testutil "github.com/habitat-network/habitat/internal/login/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// newTestGroup creates an org.atgrp group with creator as its admin, backed
// by throwaway storage, and returns the store serving it.
func newTestGroup(t *testing.T, creator syntax.DID) (*atgrp.Store, *spaces.Store, syntax.DID) {
	t.Helper()
	db := dbtestutil.NewDB(t, spaces.Models(), hive.Models())
	spaceStore := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	hve, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	group, err := atgrp.NewProvisioner(db, spaceStore, hve).CreateGroup(
		t.Context(), atgrp.CreateGroupInput{
			Handle:  "acme",
			Creator: creator,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Acme"},
		},
	)
	require.NoError(t, err)
	return atgrp.NewStore(db, spaceStore), spaceStore, group
}

func TestOAuthServerErrorPaths(t *testing.T) {
	t.Run("NewOAuthServer rejects invalid secret", func(t *testing.T) {
		_, err := NewOAuthServer(
			[]byte("not valid base64"),
			nil, nil, nil, nil, noop.Meter{},
			"https://habitat.example",
			NewJWTBearerStore(),
			fakeGroups{},
			nil,
			nil,
			"",
		)
		require.Error(t, err)
	})

	// Common setup for all handler tests.
	db := dbtestutil.NewDB(t, Models())
	secretStr, err := encrypt.GenerateKey()
	require.NoError(t, err)
	secret, err := encrypt.ParseKey(secretStr)
	require.NoError(t, err)
	oauthSrv, err := NewOAuthServer(
		secret,
		&login.Router{
			Pds: login_testutil.NewPassthroughProvider(t),
		},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"",
	)
	require.NoError(t, err)

	server := newOAuthTestServer(t, oauthSrv, map[string]http.HandlerFunc{
		"/resource": func(w http.ResponseWriter, r *http.Request) { oauthSrv.Validate(w, r) },
	})

	t.Run("CanHandle returns true for oauth header", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{}).
			SignedString(secret)
		require.NoError(t, err)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Habitat-Auth-Method", "oauth")
		require.True(t, oauthSrv.CanHandle(r))
	})

	t.Run("CanHandle returns false without oauth header", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		require.False(t, oauthSrv.CanHandle(r))
	})

	t.Run("HandleAuthorize rejects request missing OAuth params", func(t *testing.T) {
		// No client_id, redirect_uri, etc. — fosite will reject the authorize request.
		resp, err := server.Client().Get(server.URL + "/oauth/authorize")
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.NotEqual(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("HandleCallback rejects request with no session flash", func(t *testing.T) {
		// No prior /authorize call, so the session contains no flash data.
		resp, err := server.Client().Get(server.URL + "/oauth-callback")
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})

	t.Run("HandleToken rejects invalid token request", func(t *testing.T) {
		resp, err := server.Client().Post(
			server.URL+"/oauth/token",
			"application/x-www-form-urlencoded",
			http.NoBody,
		)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.NotEqual(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("Validate rejects request with no token", func(t *testing.T) {
		resp, err := server.Client().Get(server.URL + "/resource")
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})

	t.Run("Validate rejects malformed JWT", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, server.URL+"/resource", http.NoBody)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer not.a.valid.jwt")
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})
}

func TestHandleCallbackDIDNotInAllowlist(t *testing.T) {
	db := dbtestutil.NewDB(t, Models())
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)

	pds := login_testutil.NewPassthroughProvider(t)
	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")
	oauthServer, err := NewOAuthServer(
		bytes,
		&login.Router{
			Pds: pds,
		},
		dummyDir,
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"",
	)
	require.NoError(t, err)

	server := newOAuthTestServer(t, oauthServer, nil)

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
	}

	clientApp := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/client-metadata.json":
				w.Header().Set("Content-Type", "application/json")
				require.NoError(t, json.NewEncoder(w).Encode(&oauth.ClientMetadata{
					ClientID:                "http://" + r.Host + "/client-metadata.json",
					RedirectURIs:            []string{"http://" + r.Host + "/oauth-callback"},
					ResponseTypes:           []string{"code"},
					GrantTypes:              []string{"authorization_code", "refresh_token"},
					Scope:                   "atproto",
					TokenEndpointAuthMethod: "none",
					DPoPBoundAccessTokens:   true,
				}))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}),
	)
	defer clientApp.Close()

	config.ClientID = clientApp.URL + "/client-metadata.json"
	config.RedirectURL = clientApp.URL + "/oauth-callback"

	authRequest, err := http.NewRequest(http.MethodGet, config.AuthCodeURL(
		"test-state",
		oauth2.S256ChallengeOption(verifier),
	)+"&handle=did:web:example.did.com", http.NoBody)
	require.NoError(t, err)

	// CheckRedirect stops the client from following past the callback so we can
	// inspect its status code directly.
	server.Client().CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}

	// Drive the flow until it hits /oauth-callback — the server follows redirects
	// through the dummy PDS and stops at the first non-redirect from /oauth-callback.
	httpClient := server.Client()
	resp, err := httpClient.Do(authRequest)
	require.NoError(t, err)
	_ = resp.Body.Close()

	// Follow redirects manually until we reach /oauth-callback.
	for resp.StatusCode == http.StatusSeeOther {
		loc := resp.Header.Get("Location")
		nextReq, reqErr := http.NewRequest(http.MethodGet, loc, http.NoBody)
		require.NoError(t, reqErr)
		resp, err = httpClient.Do(nextReq)
		require.NoError(t, err)
		_ = resp.Body.Close()
		if nextReq.URL.Path == "/oauth-callback" {
			break
		}
	}

	require.Equal(t, http.StatusSeeOther /* What fosite authorize error uses */, resp.StatusCode)
}

func TestOAuthServerE2E(t *testing.T) {
	// setup test database
	db := dbtestutil.NewDB(t, Models())

	// Generate RSA key for JWT signing
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err, "failed to generate secret")
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)

	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")
	pds := login_testutil.NewPassthroughProvider(t)
	oauthServer, err := NewOAuthServer(
		bytes,
		&login.Router{
			Pds: pds,
		},
		dummyDir,
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"",
	)
	require.NoError(t, err, "failed to setup oauth server")

	// setup http server oauth client to make requests to
	server := newOAuthTestServer(t, oauthServer, map[string]http.HandlerFunc{
		"/resource": func(w http.ResponseWriter, r *http.Request) {
			require.True(t, oauthServer.CanHandle(r))
			credInfo, ok := oauthServer.Validate(w, r)
			require.True(t, ok, "failed to validate token")
			require.Equal(t, syntax.DID("did:web:example.did.com"), credInfo.Subject)
		},
	})
	jar, err := cookiejar.New(nil)
	require.NoError(t, err, "failed to create cookie jar")
	server.Client().Jar = jar
	// set the server's oauthClient redirectUri now that we know the url
	pds.RedirectURI = server.URL + "/oauth-callback"

	// setup client app that oauth server can make requests to
	verifier := oauth2.GenerateVerifier()
	config := &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL:  server.URL + "/oauth/authorize",
			TokenURL: server.URL + "/oauth/token",
		},
	}
	clientApp := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/client-metadata.json":
				w.Header().Set("Content-Type", "application/json")
				err := json.NewEncoder(w).Encode(&oauth.ClientMetadata{
					ClientID:                "http://" + r.Host + "/client-metadata.json",
					RedirectURIs:            []string{"http://" + r.Host + "/oauth-callback"},
					ResponseTypes:           []string{"code"},
					GrantTypes:              []string{"authorization_code", "refresh_token"},
					Scope:                   "atproto",
					TokenEndpointAuthMethod: "none",
					DPoPBoundAccessTokens:   true,
				})
				require.NoError(t, err, "failed to encode client metadata")
				return
			case "/oauth-callback":
				ctx := context.WithValue(r.Context(), oauth2.HTTPClient, server.Client())
				token, err := config.Exchange(
					ctx,
					r.URL.Query().Get("code"),
					oauth2.VerifierOption(verifier),
				)
				require.NoError(t, err, "failed to exchange token")
				require.NoError(t, json.NewEncoder(w).Encode(token))
				return
			default:
				t.Logf("unknown client app path: %v", r.URL.Path)
				t.Fail()
			}
		}),
	)
	defer clientApp.Close()

	// Set the client app's OAuth configuration now that we know the url
	config.ClientID = clientApp.URL + "/client-metadata.json"
	config.RedirectURL = clientApp.URL + "/oauth-callback"

	// create authorize request
	authRequest, err := http.NewRequest(http.MethodGet, config.AuthCodeURL(
		"test-state",
		oauth2.S256ChallengeOption(verifier),
	)+"&handle=did:web:example.did.com", http.NoBody)
	require.NoError(t, err)

	// approve the request, and follow redirects all the way to token response
	result := approveConsent(t, server, authRequest)
	respBytes, err := io.ReadAll(result.Body)
	require.NoError(t, err, "failed to read response body")
	require.NoError(t, result.Body.Close())
	require.Equal(
		t,
		http.StatusOK,
		result.StatusCode,
		"authorize request failed: %s",
		respBytes,
	)

	token := &oauth2.Token{}
	require.NoError(t, json.Unmarshal(respBytes, token), "failed to decode token")
	require.NotEmpty(t, token.AccessToken, "access token should not be empty")
	require.NotEmpty(t, token.RefreshToken, "refresh token should not be empty")

	// use server as the oauth client http client because of it has the tls cert
	oauthClientCtx := context.WithValue(
		context.Background(),
		oauth2.HTTPClient,
		server.Client(),
	)
	client := config.Client(oauthClientCtx, token)

	resp, err := client.Get(server.URL + "/resource")
	require.NoError(t, err, "failed to make resource request")
	respBytes, err = io.ReadAll(resp.Body)
	require.NoError(t, err, "failed to read response body")
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "resource request failed: %s", respBytes)

	// force expire the token to test refresh
	token.Expiry = time.Now().Add(-time.Hour)
	client = config.Client(oauthClientCtx, token)

	// retry to test refresh
	resp, err = client.Get(server.URL + "/resource")
	require.NoError(t, err, "failed to make resource request")
	respBytes, err = io.ReadAll(resp.Body)
	require.NoError(t, err, "failed to read response body")
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "resource request failed: %s", respBytes)
}

// TestOAuthServerAuthenticatesHiveServedIdentity drives the full authorization
// code flow for an identity minted and served entirely by hive (not by any
// public-facing did:web host or the PLC directory). It asserts that the OAuth
// server resolves the user's handle to a DID, and the DID back to an identity,
// using only hive's internal store — no DNS or HTTP-based identity resolution
// is configured or reachable for the domain used here.
func TestOAuthServerAuthenticatesHiveServedIdentity(t *testing.T) {
	// memberDomain deliberately isn't a resolvable public host: hive must be
	// able to serve this identity without any network-based did:web lookup.
	const memberDomain = "unreachable.invalid"
	const pearDomain = "pear." + memberDomain

	hiveDB := dbtestutil.NewDB(t, Models(), hive.Models())
	h, err := hive.NewHive(memberDomain, pearDomain, hiveDB)
	require.NoError(t, err, "failed to create hive")

	// Mint the hive-served identity the OAuth server resolves the handle to.
	member, err := h.MintIdentity(t.Context(), "alice", "acme")
	require.NoError(t, err, "failed to mint hive-served identity")

	// setup test database
	db := dbtestutil.NewDB(t, Models())

	// Generate RSA key for JWT signing
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err, "failed to generate secret")
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)

	pds := login_testutil.NewPassthroughProvider(t)
	oauthServer, err := NewOAuthServer(
		bytes,
		&login.Router{
			Pds: pds,
		},
		h, // the OAuth server resolves handles/DIDs via hive, not a public directory
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"",
	)
	require.NoError(t, err, "failed to setup oauth server")

	// setup http server oauth client to make requests to
	server := newOAuthTestServer(t, oauthServer, map[string]http.HandlerFunc{
		"/resource": func(w http.ResponseWriter, r *http.Request) {
			credInfo, ok := oauthServer.Validate(w, r)
			require.True(t, ok, "failed to validate token")
			require.Equal(t, member.DID, credInfo.Subject)
			require.Equal(t, authn.ValidatorMethodOAuth, credInfo.Method)
		},
	})
	jar, err := cookiejar.New(nil)
	require.NoError(t, err, "failed to create cookie jar")
	server.Client().Jar = jar
	// set the server's oauthClient redirectUri now that we know the url
	pds.RedirectURI = server.URL + "/oauth-callback"

	// setup client app that oauth server can make requests to
	verifier := oauth2.GenerateVerifier()
	config := &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL:  server.URL + "/oauth/authorize",
			TokenURL: server.URL + "/oauth/token",
		},
	}
	clientApp := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/client-metadata.json":
				w.Header().Set("Content-Type", "application/json")
				err := json.NewEncoder(w).Encode(&oauth.ClientMetadata{
					ClientID:                "http://" + r.Host + "/client-metadata.json",
					RedirectURIs:            []string{"http://" + r.Host + "/oauth-callback"},
					ResponseTypes:           []string{"code"},
					GrantTypes:              []string{"authorization_code", "refresh_token"},
					Scope:                   "atproto",
					TokenEndpointAuthMethod: "none",
					DPoPBoundAccessTokens:   true,
				})
				require.NoError(t, err, "failed to encode client metadata")
				return
			case "/oauth-callback":
				ctx := context.WithValue(r.Context(), oauth2.HTTPClient, server.Client())
				token, err := config.Exchange(
					ctx,
					r.URL.Query().Get("code"),
					oauth2.VerifierOption(verifier),
				)
				require.NoError(t, err, "failed to exchange token")
				require.NoError(t, json.NewEncoder(w).Encode(token))
				return
			default:
				t.Logf("unknown client app path: %v", r.URL.Path)
				t.Fail()
			}
		}),
	)
	defer clientApp.Close()

	// Set the client app's OAuth configuration now that we know the url
	config.ClientID = clientApp.URL + "/client-metadata.json"
	config.RedirectURL = clientApp.URL + "/oauth-callback"

	// create authorize request, identifying the user by their hive-served handle
	authRequest, err := http.NewRequest(http.MethodGet, config.AuthCodeURL(
		"test-state",
		oauth2.S256ChallengeOption(verifier),
	)+"&handle="+member.Handle.String(), http.NoBody)
	require.NoError(t, err)

	// approve the request, and follow redirects all the way to token response
	result := approveConsent(t, server, authRequest)
	respBytes, err := io.ReadAll(result.Body)
	require.NoError(t, err, "failed to read response body")
	require.NoError(t, result.Body.Close())
	require.Equal(
		t,
		http.StatusOK,
		result.StatusCode,
		"authorize request failed: %s",
		respBytes,
	)

	token := &oauth2.Token{}
	require.NoError(t, json.Unmarshal(respBytes, token), "failed to decode token")
	require.NotEmpty(t, token.AccessToken, "access token should not be empty")

	// use server as the oauth client http client because it has the tls cert
	oauthClientCtx := context.WithValue(
		context.Background(),
		oauth2.HTTPClient,
		server.Client(),
	)
	client := config.Client(oauthClientCtx, token)

	resp, err := client.Get(server.URL + "/resource")
	require.NoError(t, err, "failed to make resource request")
	respBytes, err = io.ReadAll(resp.Body)
	require.NoError(t, err, "failed to read response body")
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "resource request failed: %s", respBytes)
}

// approveConsent sends authRequest with server's client, whose cookie jar makes
// it one browser, approves the consent page it leads to, and follows the answer
// to the client app.
func approveConsent(
	t *testing.T, server *httptest.Server, authRequest *http.Request,
) *http.Response {
	t.Helper()
	page, err := server.Client().Do(authRequest)
	require.NoError(t, err, "failed to make authorize request")
	require.NoError(t, page.Body.Close())
	require.Equal(t, consentPath, page.Request.URL.Path)
	res, err := server.Client().PostForm(server.URL+"/oauth/consent", url.Values{
		"request": {requestOf(t, page.Request.URL)},
	})
	require.NoError(t, err, "failed to approve")
	return res
}

// acquireAccessToken drives the full authorization code flow and returns the
// resulting bearer access token issued by srv.
func acquireAccessToken(
	t *testing.T,
	srv *OAuthServer,
	pds *login_testutil.PassthroughProvider,
) string {
	t.Helper()
	flowServer := newOAuthTestServer(t, srv, nil)

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	flowServer.Client().Jar = jar
	pds.RedirectURI = flowServer.URL + "/oauth-callback"

	verifier := oauth2.GenerateVerifier()
	oauthCfg := &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL:  flowServer.URL + "/oauth/authorize",
			TokenURL: flowServer.URL + "/oauth/token",
		},
	}

	var capturedToken string
	clientApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			w.Header().Set("Content-Type", "application/json")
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
			ctx := context.WithValue(r.Context(), oauth2.HTTPClient, flowServer.Client())
			token, exchangeErr := oauthCfg.Exchange(
				ctx,
				r.URL.Query().Get("code"),
				oauth2.VerifierOption(verifier),
			)
			require.NoError(t, exchangeErr)
			capturedToken = token.AccessToken
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(clientApp.Close)

	oauthCfg.ClientID = clientApp.URL + "/client-metadata.json"
	oauthCfg.RedirectURL = clientApp.URL + "/oauth-callback"

	authReq, err := http.NewRequest(http.MethodGet, oauthCfg.AuthCodeURL(
		"test-state",
		oauth2.S256ChallengeOption(verifier),
	)+"&handle=did:web:example.did.com", http.NoBody)
	require.NoError(t, err)
	resp := approveConsent(t, flowServer, authReq)
	defer func() { _ = resp.Body.Close() }()
	require.NotEmpty(t, capturedToken, "no access token captured during OAuth flow")
	return capturedToken
}

// TestValidate tests every error and success pathway of OAuthServer.Validate.
func TestValidate(t *testing.T) {
	db := dbtestutil.NewDB(t, Models())
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	require.NoError(t, err)
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)

	// newSrv creates an OAuthServer sharing the same secret and database.
	// Stateless JWT introspection means tokens issued by any server here are
	// valid for all others created with the same secret.
	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")
	newSrv := func() (*OAuthServer, *login_testutil.PassthroughProvider) {
		p := login_testutil.NewPassthroughProvider(t)
		s, srvErr := NewOAuthServer(
			bytes,
			&login.Router{
				Pds: p,
			},
			dummyDir,
			db,
			keyval_testutil.New(t),
			noop.Meter{},
			"https://habitat.example",
			NewJWTBearerStore(),
			fakeGroups{},
			nil,
			nil,
			"",
		)
		require.NoError(t, srvErr)
		return s, p
	}

	// Issue a real JWT via the complete OAuth flow.
	srv, pds := newSrv()
	validToken := acquireAccessToken(t, srv, pds)

	// callValidate issues a GET against a minimal HTTP server wrapping srv.Validate
	// and returns the HTTP status code together with Validate's return values.
	callValidate := func(srv *OAuthServer, bearerToken string) (status int, did *authn.CredentialInfo, ok bool, header http.Header) {
		var (
			mu     sync.Mutex
			retDID *authn.CredentialInfo
			retOK  bool
		)
		httpSrv := httptest.NewServer(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				d, o := srv.Validate(w, r)
				mu.Lock()
				retDID, retOK = d, o
				mu.Unlock()
			}),
		)
		defer httpSrv.Close()
		req, reqErr := http.NewRequest(http.MethodGet, httpSrv.URL+"/", http.NoBody)
		require.NoError(t, reqErr)
		if bearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		resp, doErr := http.DefaultClient.Do(req)
		require.NoError(t, doErr)
		require.NoError(t, resp.Body.Close())
		mu.Lock()
		defer mu.Unlock()
		return resp.StatusCode, retDID, retOK, resp.Header
	}

	t.Run("missing token returns !ok", func(t *testing.T) {
		srvEmpty, _ := newSrv()
		status, _, ok, _ := callValidate(srvEmpty, "")
		require.False(t, ok)
		require.NotEqual(t, http.StatusOK, status)

		srvBad, _ := newSrv()
		status, _, ok, _ = callValidate(srvBad, "not.a.valid.jwt")
		require.False(t, ok)
		require.NotEqual(t, http.StatusOK, status)
	})

	t.Run("valid token for member returns DID and ok with 200", func(t *testing.T) {
		srv, _ := newSrv()
		status, credInfo, ok, _ := callValidate(srv, validToken)
		require.True(t, ok)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, syntax.DID("did:web:example.did.com"), credInfo.Subject)
	})

	t.Run("Authenticate names a personal session's account and writes nothing", func(t *testing.T) {
		srv, _ := newSrv()
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		r.Header.Set("Authorization", "DPoP "+validToken)
		require.True(t, srv.CanHandle(r))
		caller, err := srv.Authenticate(r)
		require.NoError(t, err)
		subject, ok := caller.Subject()
		require.True(t, ok)
		require.Equal(t, syntax.DID("did:web:example.did.com"), subject)
		_, ok = caller.AsGroupSession()
		require.False(t, ok)

		r.Header.Set("Authorization", "Bearer not.a.valid.jwt")
		caller, err = srv.Authenticate(r)
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
		// By this name the response carries the invalid_token challenge
		// Validate sets below.
		require.ErrorIs(t, err, authn.ErrInvalidToken)
		require.Nil(t, caller)
	})

	t.Run("invalid token 401 sets WWW-Authenticate for client-side refresh", func(t *testing.T) {
		// indigo's oauth.ClientSession.DoWithAuth only triggers a token
		// refresh when it sees this exact header (RFC 6750 error="invalid_token")
		// on a 401 response; without it, clients treat expiry as a hard failure.
		srv, _ := newSrv()
		status, _, ok, header := callValidate(srv, "not.a.valid.jwt")
		require.False(t, ok)
		require.Equal(t, http.StatusUnauthorized, status)
		require.Equal(t, `Bearer error="invalid_token"`, header.Get("WWW-Authenticate"))
	})
}

func TestValidateWithScopeChecking(t *testing.T) {
	db := dbtestutil.NewDB(t, Models())
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)

	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")
	newSrv := func() (*OAuthServer, *login_testutil.PassthroughProvider) {
		p := login_testutil.NewPassthroughProvider(t)
		s, srvErr := NewOAuthServer(
			bytes,
			&login.Router{
				Pds: p,
			},
			dummyDir,
			db,
			keyval_testutil.New(t),
			noop.Meter{},
			"https://habitat.example",
			NewJWTBearerStore(),
			fakeGroups{},
			nil,
			nil,
			"",
		)
		require.NoError(t, srvErr)
		return s, p
	}

	t.Run("token passes with no scope requirement", func(t *testing.T) {
		srv, pds := newSrv()
		token := acquireAccessToken(t, srv, pds)
		_, _, err := srv.ValidateRaw(t.Context(), token)
		require.NoError(t, err)
	})

	t.Run("valid token returns DID and ok", func(t *testing.T) {
		srv, pds := newSrv()
		token := acquireAccessToken(t, srv, pds)
		credInfo, ok, err := srv.ValidateRaw(t.Context(), token)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, syntax.DID("did:web:example.did.com"), credInfo.Subject)
	})
}

// TestIndigoClientApp exercises the full OAuth 2.0 authorization code flow
// (PAR → authorize → callback → token → resource) using the indigo
// oauth.ClientApp. Unlike the existing TestOAuthServerE2E which uses Go's
// standard x/oauth2 library, this test drives the flow with indigo's DPoP-bound
// SendInitialTokenRequest, ResumeSession, and ClientSession.DoWithAuth.
//
// The flow is run for three kinds of client: two public clients (one whose
// metadata is fetched from a published client metadata document, and a
// localhost development client whose metadata the server synthesizes from the
// client_id itself, see localhost.go) and one confidential client that signs
// client assertions (private_key_jwt).
func TestIndigoClientApp(t *testing.T) {
	t.Run("client metadata document", func(t *testing.T) {
		runIndigoClientAppFlow(t, func(clientAppURL string) oauth.ClientConfig {
			return oauth.NewPublicConfig(
				clientAppURL+"/client-metadata.json",
				clientAppURL+"/oauth-callback",
				[]string{"atproto"},
			)
		})
	})

	// The client app is served on a loopback address, so its callback URL is a
	// valid localhost-client redirect_uri.
	t.Run("localhost client id", func(t *testing.T) {
		runIndigoClientAppFlow(t, func(clientAppURL string) oauth.ClientConfig {
			return oauth.NewLocalhostConfig(
				clientAppURL+"/oauth-callback",
				[]string{"atproto"},
			)
		})
	})

	t.Run("confidential client (private_key_jwt)", func(t *testing.T) {
		runIndigoClientAppFlow(t, func(clientAppURL string) oauth.ClientConfig {
			config := oauth.NewPublicConfig(
				clientAppURL+"/client-metadata.json",
				clientAppURL+"/oauth-callback",
				[]string{"atproto"},
			)
			key, err := atcrypto.GeneratePrivateKeyP256()
			require.NoError(t, err)
			require.NoError(t, config.SetClientSecret(key, "test-key"))
			return config
		})
	})
}

// runIndigoClientAppFlow drives one full indigo ClientApp authorization code
// flow. config builds the client configuration from the URL the client app's
// test server ends up listening on.
func runIndigoClientAppFlow(t *testing.T, config func(clientAppURL string) oauth.ClientConfig) {
	// The disambiguation page returns a handle, which the OAuth server resolves
	// (via hive) to the member's hive-served DID; it then signs that DID in
	// through the atproto (passthrough) provider, which stands in for the PDS
	// OAuth dance and reports the member's external atproto login DID on
	// exchange.
	const pdsLoginDID = "did:web:example.did.com"

	db := dbtestutil.NewDB(t, Models())
	loginProvider := login_testutil.NewPassthroughProvider(t)
	loginProvider.LoginID = pdsLoginDID
	dir := pdsoauth.NewDummyDirectory("https://habitat.example")
	oauthServer, err := NewOAuthServer(
		encrypt.TestKey,
		&login.Router{
			Pds: loginProvider,
		},
		dir,
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"",
	)
	require.NoError(t, err)

	server := newOAuthTestServer(t, oauthServer, map[string]http.HandlerFunc{
		"/resource": func(w http.ResponseWriter, r *http.Request) { oauthServer.Validate(w, r) },
	})
	loginProvider.RedirectURI = "https://habitat.example/oauth-callback"

	// Client app serves the client's metadata document (with JWKS for
	// confidential clients) and echoes back the fosite authorization code at
	// its own callback URL.
	var conf oauth.ClientConfig
	clientApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			w.Header().Set("Content-Type", "application/json")
			metadata := conf.ClientMetadata()
			jwks := conf.PublicJWKS()
			metadata.JWKS = &jwks
			require.NoError(t, json.NewEncoder(w).Encode(metadata))
		case "/oauth-callback":
			t.Logf("callback: %s", r.URL.String())
			w.Header().Set("Content-Type", "application/json")
			err := json.NewEncoder(w).Encode(map[string]string{
				"state":        r.URL.Query().Get("state"),
				"code":         r.URL.Query().Get("code"),
				"redirect_uri": r.URL.Query().Get("redirect_uri"),
				"iss":          r.URL.Query().Get("iss"),
				"scope":        r.URL.Query().Get("scope"),
			})
			require.NoError(t, err)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(clientApp.Close)

	// Build the indigo ClientApp with the client config and an in-memory
	// store.  We override the HTTP client so that it trusts the test server's
	// TLS certificate and override the identity directory with our dummy so
	// that ProcessCallback can resolve DIDs.
	conf = config(clientApp.URL)
	indigoApp := oauth.NewClientApp(&conf, oauth.NewMemStore())

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := &http.Client{Jar: jar, Transport: &roundTripper{t: t, server: server}}
	indigoApp.Client = client
	indigoApp.Resolver.Client = client
	// indigo resolves the token subject DID to a PDS host and then to an auth
	// server; point every DID at the habitat issuer so that resolution matches.
	indigoApp.Dir = dir

	redirect, err := indigoApp.StartAuthFlow(
		t.Context(),
		"example.handle.com",
	)
	require.NoError(t, err)

	// indigo pushes the handle as the login hint, so the flow goes straight
	// to sign-in and never needs the disambiguation page (see
	// TestHandleAuthorizeDisambiguation for that).
	b := newTestBrowserAt(t, "https://habitat.example", server.Config.Handler, client.Transport)
	landed := b.get(redirect)

	// The flow lands on the consent page, whose props describe the pending
	// request (scopes + client metadata) instead of finishing the flow.
	require.Equal(t, http.StatusOK, landed.status, landed.body)
	require.Equal(t, consentPath, landed.url.Path)
	// The browser serves habitat.example from the test server's handler, so
	// it stays on habitat.example, where its cookies are.
	consentPage := b.visit(landed.url.RequestURI()).
		AssertInertia("login/consent").
		AssertProp("scopes", []string{"atproto"})

	// Submitting consent (POST) grants the requested scopes and completes the
	// authorization, redirecting to the client's callback with a code.
	consentResp := b.post(
		"/oauth/consent",
		url.Values{"request": {consentPage.Prop[string]("request")}},
	)
	var respJson map[string]string
	require.NoError(t, json.Unmarshal([]byte(consentResp.body), &respJson))
	t.Logf("respJson: %v", respJson)
	require.NotEmpty(t, respJson["code"])

	_, err = indigoApp.ProcessCallback(t.Context(), url.Values{
		"code":         []string{respJson["code"]},
		"state":        []string{respJson["state"]},
		"redirect_uri": []string{respJson["redirect_uri"]},
		"iss":          []string{respJson["iss"]},
	})
	require.NoError(t, err)
}

type roundTripper struct {
	t      *testing.T
	server *httptest.Server
}

func (rt *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	fmt.Fprintf(os.Stderr, "DEBUG roundTripper original URL=%s\n", req.URL.String())
	fmt.Fprintf(os.Stderr, "DEBUG roundTripper cookies=%q\n", req.Header.Get("Cookie"))
	if req.URL.Host == "habitat.example" {
		url, err := url.Parse(rt.server.URL + req.URL.RequestURI())
		require.NoError(rt.t, err)
		// A copy, since the client reads the original's URL afterward to
		// resolve redirects and keep cookies for habitat.example.
		req = req.Clone(req.Context())
		req.URL = url
		fmt.Fprintf(os.Stderr, "DEBUG roundTripper rewritten URL=%s\n", req.URL.String())
	}
	resp, err := rt.server.Client().Transport.RoundTrip(req)
	if err == nil {
		fmt.Fprintf(
			os.Stderr,
			"DEBUG roundTripper response status=%d set-cookie=%q\n",
			resp.StatusCode,
			resp.Header.Get("Set-Cookie"),
		)
	}
	return resp, err
}

// TestHandleAuthorizeDisambiguation exercises the disambiguation redirect: when
// an authorize request arrives without a handle, the server redirects to the
// disambiguation page; the page (simulated here) re-issues the request with
// a handle, and the flow completes normally.
func TestHandleAuthorizeDisambiguation(t *testing.T) {
	db := dbtestutil.NewDB(t, Models())
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)

	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")
	pds := login_testutil.NewPassthroughProvider(t)
	oauthServer, err := NewOAuthServer(
		bytes,
		&login.Router{
			Pds: pds,
		},
		dummyDir,
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"",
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
	}

	var capturedToken string
	clientApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			w.Header().Set("Content-Type", "application/json")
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
			token, exchangeErr := config.Exchange(
				ctx,
				r.URL.Query().Get("code"),
				oauth2.VerifierOption(verifier),
			)
			require.NoError(t, exchangeErr)
			capturedToken = token.AccessToken
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(map[string]string{
				"token": token.AccessToken,
			}))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(clientApp.Close)

	config.ClientID = clientApp.URL + "/client-metadata.json"
	config.RedirectURL = clientApp.URL + "/oauth-callback"

	// Make an authorize request WITHOUT a handle — the server should redirect
	// to the disambiguation page, whose form re-issues the request with a
	// handle, and the full OAuth flow completes.
	b := newTestBrowser(t, server)
	landed := b.get(config.AuthCodeURL("test-state", oauth2.S256ChallengeOption(verifier)))
	require.Equal(t, http.StatusOK, landed.status, landed.body)
	require.Equal(t, disambiguationPath, landed.url.Path,
		"disambiguation page should have been visited")
	page := b.visit(landed.url.String()).AssertInertia("login/disambiguate")
	result := b.get("/oauth/authorize?" + url.Values{
		"request_uri":    {page.Prop[string]("request")},
		"disambiguation": {"did:web:example.did.com"},
	}.Encode())
	require.Equal(t, consentPath, result.url.Path, result.body)
	require.Empty(t, capturedToken, "no token before consent")
	result = b.post("/oauth/consent", url.Values{"request": {requestOf(t, result.url)}})
	require.Equal(t, http.StatusOK, result.status, "authorize request failed: %s", result.body)
	require.NotEmpty(t, capturedToken, "OAuth flow should complete after disambiguation")
}

// TestHandleOpensocialSignInE2E drives the full authorization code flow for a
// group identity: the authorize request redirects to the group login page
// (still served at /ui/login/opensocial) instead of straight to a login
// provider, a member submits their handle, the flow completes via PDS login,
// and the client's app-access grant is recorded once the token is issued.
func TestHandleOpensocialSignInE2E(t *testing.T) {
	t.Run("admin consents", func(t *testing.T) {
		runOpensocialSignIn(t, false, false)
	})
	t.Run("admin removed before consent", func(t *testing.T) {
		runOpensocialSignIn(t, true, false)
	})
	// An admin whose identity was minted for their email has no PDS to sign
	// in through: they sign in the way they do for themselves.
	t.Run("admin signs in with their email", func(t *testing.T) {
		runOpensocialSignIn(t, false, true)
	})
}

func runOpensocialSignIn(t *testing.T, removeAdmin, emailAdmin bool) {
	t.Helper()
	db := dbtestutil.NewDB(t, Models())
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)

	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")
	pds := login_testutil.NewPassthroughProvider(t)
	adminDID := syntax.DID("did:web:example.did.com") // dummyDir resolves any handle to this DID
	groups, spaceStore, orgDID := newTestGroup(t, adminDID)

	router := &login.Router{Pds: pds}
	google := login_testutil.NewPassthroughProvider(t)
	if emailAdmin {
		emailStore := emaildomain.NewStore(dbtestutil.NewDB(t, emaildomain.Models()))
		require.NoError(t, emailStore.Provision(t.Context(), "admin@gmail.com", "", adminDID))
		router.Google = google
		router.EmailStore = emailStore
	}
	oauthServer, err := NewOAuthServer(
		bytes,
		router,
		dummyDir,
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		groups,
		nil,
		nil,
		"",
	)
	require.NoError(t, err)

	server := newOAuthTestServer(t, oauthServer, nil)
	pds.RedirectURI = server.URL + "/oauth-callback"
	google.RedirectURI = server.URL + "/oauth-callback"

	verifier := oauth2.GenerateVerifier()
	config := &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL:  server.URL + "/oauth/authorize",
			TokenURL: server.URL + "/oauth/token",
		},
	}

	var capturedToken string
	clientApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			w.Header().Set("Content-Type", "application/json")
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
			token, exchangeErr := config.Exchange(
				ctx,
				r.URL.Query().Get("code"),
				oauth2.VerifierOption(verifier),
			)
			require.NoError(t, exchangeErr)
			capturedToken = token.AccessToken
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(map[string]string{
				"token": token.AccessToken,
			}))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(clientApp.Close)

	config.ClientID = clientApp.URL + "/client-metadata.json"
	config.RedirectURL = clientApp.URL + "/oauth-callback"
	config.Scopes = []string{"atproto"}

	// The group login page: it shows the org profile, then submits the
	// admin's handle.
	b := newTestBrowser(t, server)
	landed := b.get(config.AuthCodeURL("test-state", oauth2.S256ChallengeOption(verifier)) +
		"&handle=" + url.QueryEscape(orgDID.String()))
	require.Equal(t, http.StatusOK, landed.status, landed.body)
	require.Equal(t, opensocialPath, landed.url.Path)
	page := b.visit(landed.url.String()).
		AssertInertia("login/opensocial").
		// The opensocial login page has the org profile.
		AssertProp("orgProfile.displayName", "Acme")
	toPDS := b.inertiaPost("/oauth/opensocial", url.Values{
		"request": {page.Prop[string]("request")},
		"handle":  {"admin.example.com"},
	})
	require.Equal(t, http.StatusConflict, toPDS.status, toPDS.body)
	pdsLocation := toPDS.header.Get("X-Inertia-Location")
	// The admin is sent to whichever provider they sign in with themselves.
	provider := pds
	if emailAdmin {
		provider = google
	}
	require.True(t, strings.HasPrefix(pdsLocation, provider.Server.URL), pdsLocation)

	landed = b.get(pdsLocation)
	require.Equal(t, http.StatusOK, landed.status, landed.body)
	require.Equal(t, consentPath, landed.url.Path, "legacy group sign-in should reach consent")
	consentPage := b.visit(landed.url.String()).AssertInertia("login/consent")
	if removeAdmin {
		// Another admin first, since a group keeps at least one.
		_, err := groups.CreateMembership(
			t.Context(), orgDID, "did:plc:other-admin",
			[]string{atgrp.AdminRole, atgrp.MemberRole},
		)
		require.NoError(t, err)
		require.NoError(t, groups.DeleteMembership(t.Context(), orgDID, adminDID))
	}
	result := b.post("/oauth/consent", url.Values{"request": {consentPage.Prop[string]("request")}})
	if removeAdmin {
		require.Equal(t, http.StatusUnauthorized, result.status, "%s", result.body)
		require.Empty(t, capturedToken)
		return
	}
	require.Equal(t, http.StatusOK, result.status, "authorize request failed: %s", result.body)

	require.NotEmpty(t, capturedToken, "OAuth flow should complete after opensocial admin sign-in")
	if emailAdmin {
		require.Equal(t, "admin@gmail.com", google.LoginID, "signs in with Google as their email")
		require.Empty(t, pds.LoginID, "no PDS sign-in for an email identity")
	}
	credential, ok, err := oauthServer.ValidateRaw(t.Context(), capturedToken)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, orgDID, credential.Subject)
	require.Contains(t, credential.Scopes, "atproto")

	rkey, err := habitat_syntax.AppAccessRkey(config.ClientID)
	require.NoError(t, err)
	_, err = spaceStore.GetRecord(
		t.Context(),
		atgrp.MembersSpace(orgDID),
		orgDID,
		habitat_syntax.AppAccessCollection,
		rkey,
	)
	require.NoError(t, err, "the app's approval is recorded after token issuance")
}

// TestHandleOpensocialRejectsNonAdmin verifies that HandleOpensocial refuses
// to start a PDS login when the submitted handle doesn't resolve to an admin
// of the org, and never invokes the login provider.
func TestHandleOpensocialRejectsNonAdmin(t *testing.T) {
	db := dbtestutil.NewDB(t, Models())
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)

	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")
	pds := login_testutil.NewPassthroughProvider(t)
	// A group with no member matching the DID dummyDir will resolve the
	// submitted handle to.
	groups, _, orgDID := newTestGroup(t, "did:plc:someone-else")

	oauthServer, err := NewOAuthServer(
		bytes,
		&login.Router{
			Pds: pds,
		},
		dummyDir,
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		groups,
		nil,
		nil,
		"",
	)
	require.NoError(t, err)

	server := newOAuthTestServer(t, oauthServer, nil)

	clientApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(&oauth.ClientMetadata{
				ClientID:                "http://" + r.Host + "/client-metadata.json",
				RedirectURIs:            []string{"http://" + r.Host + "/oauth-callback"},
				ResponseTypes:           []string{"code"},
				GrantTypes:              []string{"authorization_code", "refresh_token"},
				Scope:                   "atproto",
				TokenEndpointAuthMethod: "none",
				DPoPBoundAccessTokens:   true,
			}))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(clientApp.Close)

	verifier := oauth2.GenerateVerifier()
	config := &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL: server.URL + "/oauth/authorize",
		},
		ClientID:    clientApp.URL + "/client-metadata.json",
		RedirectURL: clientApp.URL + "/oauth-callback",
	}

	b := newTestBrowser(t, server)
	resp := b.step(config.AuthCodeURL("test-state", oauth2.S256ChallengeOption(verifier)) +
		"&handle=" + url.QueryEscape(orgDID.String()))
	require.Equal(t, http.StatusSeeOther, resp.status)
	pageURL, err := url.Parse(resp.header.Get("Location"))
	require.NoError(t, err)
	require.Equal(t, opensocialPath, pageURL.Path)

	// Post, as the opensocial page does, a handle that resolves (via
	// dummyDir) to a DID with no role in the org.
	postResp := b.inertiaPost("/oauth/opensocial", url.Values{
		"request": {requestOf(t, pageURL)},
		"handle":  {"stranger.example.com"},
	})
	require.Equal(t, http.StatusUnauthorized, postResp.status)

	require.Empty(t, pds.LoginID, "login provider should never have been invoked")
}

// statefulProvider is a [login.Provider] whose flow state key is bound to the
// `state` it sends through the redirect, like the Google and PDS providers.
type statefulProvider struct {
	redirectBase string
	redirectURI  string
	loginID      string
}

func (p *statefulProvider) Authorize(
	_ context.Context,
	loginHint string,
) (string, string, string, error) {
	p.loginID = loginHint
	return p.redirectBase + "/provider?state=outer-state", "outer-state", "outer-key", nil
}

func (p *statefulProvider) Exchange(
	_ context.Context,
	query url.Values,
	providerStateKey string,
) (string, login.Profile, error) {
	if providerStateKey != "outer-key" || query.Get("state") != "outer-state" {
		return "", login.Profile{}, fmt.Errorf(
			"callback got another flow's state: %s",
			providerStateKey,
		)
	}
	return p.loginID, login.Profile{}, nil
}

// TestHandleOpensocialSurvivesNestedFlow verifies the opensocial org flow is
// still resumed at its own callback when another sign-in in the same browser
// (e.g. the member's PDS login, which pear runs against itself) binds its own
// request and hop while the provider hop is in flight. The callback must find
// the right request by the `state` it echoes back.
func TestHandleOpensocialSurvivesNestedFlow(t *testing.T) {
	db := dbtestutil.NewDB(t, Models())
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)

	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")
	pds := &statefulProvider{}
	adminDID := syntax.DID("did:web:example.did.com") // dummyDir resolves any handle to this DID
	groups, _, orgDID := newTestGroup(t, adminDID)

	oauthServer, err := NewOAuthServer(
		bytes,
		&login.Router{Pds: pds},
		dummyDir,
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		groups,
		nil,
		nil,
		"",
	)
	require.NoError(t, err)

	var outerRequest string
	server := newOAuthTestServer(t, oauthServer, map[string]http.HandlerFunc{
		"/provider": func(w http.ResponseWriter, r *http.Request) {
			// Stand in for a nested sign-in in the same browser: it binds
			// its own request and saves its own provider hop, then the
			// outer provider hop returns to the callback.
			ctx := r.Context()
			// The browser ID isn't visible to a client, so read it from the
			// record binding the outer request.
			var outer flowRecord[struct{}]
			require.NoError(t, oauthServer.flows.kv.Get(ctx, bindKey(outerRequest), &outer))
			require.NoError(t, oauthServer.flows.bind(ctx, "nested-request-key", outer.Browser))
			require.NoError(
				t,
				oauthServer.flows.saveHop(ctx, "nested-state", outer.Browser, loginHop{
					RequestKey: "nested-request-key", Subject: adminDID,
				}),
			)
			require.True(t, oauthServer.flows.owns(ctx, outerRequest, outer.Browser),
				"the outer request stays bound to this browser")
			http.Redirect(
				w, r, pds.redirectURI+"?code=dummy&state=outer-state", http.StatusSeeOther,
			)
		},
	})

	pds.redirectBase = server.URL
	pds.redirectURI = server.URL + "/oauth-callback"

	verifier := oauth2.GenerateVerifier()
	config := &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL:  server.URL + "/oauth/authorize",
			TokenURL: server.URL + "/oauth/token",
		},
	}

	var capturedToken string
	clientApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			w.Header().Set("Content-Type", "application/json")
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
			token, exchangeErr := config.Exchange(
				ctx,
				r.URL.Query().Get("code"),
				oauth2.VerifierOption(verifier),
			)
			require.NoError(t, exchangeErr)
			capturedToken = token.AccessToken
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(clientApp.Close)

	config.ClientID = clientApp.URL + "/client-metadata.json"
	config.RedirectURL = clientApp.URL + "/oauth-callback"

	b := newTestBrowser(t, server)
	landed := b.get(config.AuthCodeURL("test-state", oauth2.S256ChallengeOption(verifier)) +
		"&handle=" + url.QueryEscape(orgDID.String()))
	require.Equal(t, opensocialPath, landed.url.Path, landed.body)
	outerRequest = requestOf(t, landed.url)
	toProvider := b.inertiaPost("/oauth/opensocial", url.Values{
		"request": {outerRequest},
		"handle":  {"admin.example.com"},
	})
	require.Equal(t, http.StatusConflict, toProvider.status, toProvider.body)

	result := b.get(toProvider.header.Get("X-Inertia-Location"))
	require.Equal(t, consentPath, result.url.Path, result.body)
	result = b.post("/oauth/consent", url.Values{"request": {outerRequest}})
	require.Equal(t, http.StatusOK, result.status, "authorize request failed: %s", result.body)
	require.NotEmpty(t, capturedToken, "outer flow should resume after the nested flow")
}

// jwksHost serves an empty JWKS for every URL and records which were asked for.
type jwksHost struct {
	requested []string
}

func (h *jwksHost) RoundTrip(req *http.Request) (*http.Response, error) {
	h.requested = append(h.requested, req.URL.String())
	w := httptest.NewRecorder()
	if _, err := w.WriteString(`{"keys":[]}`); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

func TestJWKSFetchedWithOutboundClient(t *testing.T) {
	secretStr, err := encrypt.GenerateKey()
	require.NoError(t, err)
	secret, err := encrypt.ParseKey(secretStr)
	require.NoError(t, err)
	host := &jwksHost{}
	o, err := NewOAuthServer(
		secret,
		&login.Router{},
		pdsoauth.NewDummyDirectory("http://pds.url"),
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		"https://habitat.example",
		NewJWTBearerStore(),
		fakeGroups{},
		nil,
		nil,
		"",
		WithOutboundClient(&http.Client{Transport: host}),
	)
	require.NoError(t, err)

	const jwksURI = "https://client.example/jwks.json"
	_, err = o.config.GetJWKSFetcherStrategy(t.Context()).Resolve(t.Context(), jwksURI, true)
	require.NoError(t, err)
	require.Equal(t, []string{jwksURI}, host.requested)

	// Client metadata goes through the same client; the host's answer to it
	// names no client.
	const clientID = "https://client.example/client-metadata.json"
	_, err = o.storage.GetClient(t.Context(), clientID)
	require.ErrorIs(t, err, clientmetadata.ErrClientIDMismatch)
	require.Equal(t, []string{jwksURI, clientID}, host.requested)
}

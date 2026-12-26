package oauthclient

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
)

const jwtBearerGrantType = "urn:ietf:params:oauth:grant-type:jwt-bearer"

const jwtBearerIssuer = "https://habitat.example"

type jwtBearerRoundTripper struct {
	t      *testing.T
	server *httptest.Server
}

func (rt *jwtBearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Hostname() == "habitat.example" {
		u, err := url.Parse(rt.server.URL + req.URL.RequestURI())
		require.NoError(rt.t, err)
		req.URL = u
	}
	return rt.server.Client().Transport.RoundTrip(req)
}

// newJWTBearerTestClient creates an httptest server serving the client's
// metadata document, and returns the oauthclient.Client wired up to it.
func newJWTBearerTestClient(t *testing.T) *Client {
	t.Helper()
	privateKey, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	var client *oauth.ClientApp

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client-metadata.json":
			metadata := client.Config.ClientMetadata()
			metadata.GrantTypes = append(metadata.GrantTypes, jwtBearerGrantType)
			jwks := client.Config.PublicJWKS()
			metadata.JWKS = &jwks
			httpx.WriteJSON(r.Context(), w, http.StatusOK, metadata)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	keyID := "test-key"
	client = oauth.NewClientApp(
		&oauth.ClientConfig{
			ClientID:   server.URL + "/client-metadata.json",
			PrivateKey: privateKey,
			KeyID:      &keyID,
		},
		oauth.NewMemStore(),
	)

	return NewJWTBearerClient(client)
}

func setupJWTBearerTestServer(
	t *testing.T,
	approvedClientIDs ...string,
) (srv *oauthserver.OAuthServer, server *httptest.Server) {
	t.Helper()
	db := pear_testutil.NewPearDB(t)
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	bytes, err := encrypt.ParseKey(secret)
	require.NoError(t, err)
	dummyDir := pdsoauth.NewDummyDirectory("http://pds.url")

	var oauthServer *oauthserver.OAuthServer
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			oauthServer.HandleToken(w, r)
		case "/.well-known/oauth-authorization-server":
			oauthServer.HandleAuthServerMetadata(w, r)
		case "/.well-known/oauth-protected-resource":
			oauthServer.HandleProtectedResourceMetadata(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	oauthServer, err = oauthserver.NewOAuthServer(
		bytes,
		dummyDir,
		db,
		keyval_testutil.New(t),
		noop.Meter{},
		jwtBearerIssuer,
		oauthserver.NewJWTBearerStore(approvedClientIDs...),
		// The JWT bearer grant asks nothing of them.
		oauthserver.Hooks{},
	)
	require.NoError(t, err)

	return oauthServer, server
}

func TestClient_SendJWTTokenRequest(t *testing.T) {
	subject := syntax.DID("did:web:service-subject.example")
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: subject,
		Services: map[string]identity.ServiceEndpoint{
			"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: jwtBearerIssuer},
		},
	})
	client := newJWTBearerTestClient(t)
	client.Dir = dir

	t.Run("signs and exchanges an assertion for a session", func(t *testing.T) {
		srv, server := setupJWTBearerTestServer(t, client.Config.ClientID)
		rt := &jwtBearerRoundTripper{t: t, server: server}
		client.Client = &http.Client{Transport: rt}
		client.Resolver.Client = &http.Client{Transport: rt}

		sess, err := client.SendJWTTokenRequest(t.Context(), subject.String())
		require.NoError(t, err)
		require.NotEmpty(t, sess.AccessToken)
		require.Equal(t, subject, sess.AccountDID)

		credInfo, ok, err := srv.ValidateRaw(t.Context(), sess.AccessToken)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, subject, credInfo.Subject)

		stored, err := client.Store.GetSession(t.Context(), subject, sess.SessionID)
		require.NoError(t, err)
		require.Equal(t, sess.AccessToken, stored.AccessToken)

		// The session must carry a usable DPoP key: atproto access tokens are
		// always DPoP-bound (see internal/oauthserver's forced token_type),
		// so ResumeSession fails to even parse a session minted without one.
		resumed, err := client.ResumeSession(t.Context(), subject, sess.SessionID)
		require.NoError(t, err)
		require.NotNil(t, resumed)
	})

	t.Run("rejects an assertion from a client not on the allow-list", func(t *testing.T) {
		_, server := setupJWTBearerTestServer(t)
		rt := &jwtBearerRoundTripper{t: t, server: server}
		client.Client = &http.Client{Transport: rt}
		client.Resolver.Client = &http.Client{Transport: rt}

		_, err := client.SendJWTTokenRequest(t.Context(), subject.String())
		require.Error(t, err)
	})

	t.Run("rejects a public (non-confidential) client", func(t *testing.T) {
		app := oauth.NewClientApp(&oauth.ClientConfig{
			ClientID: "https://client.example/client-metadata.json",
		}, oauth.NewMemStore())
		c := NewJWTBearerClient(app)

		_, err := c.SendJWTTokenRequest(t.Context(), subject.String())
		require.Error(t, err)
	})

	t.Run("fails when the identifier can't be resolved", func(t *testing.T) {
		_, server := setupJWTBearerTestServer(t, client.Config.ClientID)
		rt := &jwtBearerRoundTripper{t: t, server: server}
		c := newJWTBearerTestClient(t)
		c.Client = &http.Client{Transport: rt}
		c.Resolver.Client = &http.Client{Transport: rt}
		c.Dir = identity.NewMockDirectory() // subject not registered

		_, err := c.SendJWTTokenRequest(t.Context(), subject.String())
		require.Error(t, err)
	})
}

// nonceServer refuses the first token request for want of a DPoP nonce, before
// next sees it, and records the assertion of each.
type nonceServer struct {
	next       http.RoundTripper
	assertions []string
}

func (s *nonceServer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path != "/oauth/token" {
		return s.next.RoundTrip(req)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, err
	}
	s.assertions = append(s.assertions, form.Get("assertion"))
	if len(s.assertions) == 1 {
		w := httptest.NewRecorder()
		w.Header().Set("DPoP-Nonce", "nonce")
		w.WriteHeader(http.StatusBadRequest)
		_, err := w.WriteString(`{"error":"use_dpop_nonce"}`)
		return w.Result(), err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	return s.next.RoundTrip(req)
}

// An assertion works once, so a retry needs another.
func TestClient_RetryHasANewAssertion(t *testing.T) {
	subject := syntax.DID("did:web:service-subject.example")
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: subject,
		Services: map[string]identity.ServiceEndpoint{
			"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: jwtBearerIssuer},
		},
	})
	client := newJWTBearerTestClient(t)
	client.Dir = dir
	_, server := setupJWTBearerTestServer(t, client.Config.ClientID)
	rt := &nonceServer{next: &jwtBearerRoundTripper{t: t, server: server}}
	client.Client = &http.Client{Transport: rt}
	client.Resolver.Client = &http.Client{Transport: rt}

	_, err := client.SendJWTTokenRequest(t.Context(), subject.String())
	require.NoError(t, err)
	require.Len(t, rt.assertions, 2)
	require.NotEqual(t, rt.assertions[0], rt.assertions[1])
}

// A service reaches the MCP server only by naming it in the assertion it signs.
func TestJWTBearerTokenAudience(t *testing.T) {
	client := newJWTBearerTestClient(t)
	srv, server := setupJWTBearerTestServer(t, client.Config.ClientID)
	const mcpResource = jwtBearerIssuer + oauthserver.MCPResourcePath

	tokenAudience := func(t *testing.T, audience ...string) []string {
		t.Helper()
		assertion := jwt.NewWithClaims(jwt.GetSigningMethod("ES256"), jwt.MapClaims{
			"iss": client.Config.ClientID,
			"sub": "did:web:service-subject.example",
			"aud": audience,
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Minute).Unix(),
			"jti": utils.RandomNonce(16),
		})
		assertion.Header["kid"] = *client.Config.KeyID
		signed, err := assertion.SignedString(client.Config.PrivateKey)
		require.NoError(t, err)

		resp, err := server.Client().PostForm(server.URL+"/oauth/token", url.Values{
			"grant_type": {jwtBearerGrantType}, "assertion": {signed},
		})
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var body struct {
			AccessToken string `json:"access_token"`
			Error       string `json:"error_description"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
		require.Equal(t, http.StatusOK, resp.StatusCode, body.Error)
		return srv.TokenAudience(body.AccessToken)
	}

	require.Contains(t, tokenAudience(t, jwtBearerIssuer, mcpResource), mcpResource)
	for _, audience := range tokenAudience(t, jwtBearerIssuer) {
		require.False(t, strings.HasPrefix(audience, mcpResource), audience)
	}
}

package oauthserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	jose "github.com/go-jose/go-jose/v3"
	"github.com/go-jose/go-jose/v3/jwt"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
)

// testVerifier is the PKCE verifier of newRequestForm's challenge.
const testVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"

// issuedTokens is what the token endpoint answers with.
type issuedTokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Subject string `json:"sub"`
	Type    string `json:"token_type"`
}

// postToken sends form to the token endpoint.
func postToken(t *testing.T, o *OAuthServer, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.HandleToken(w, r)
	return w
}

func requestTokens(t *testing.T, o *OAuthServer, form url.Values) issuedTokens {
	t.Helper()
	w := postToken(t, o, form)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	var tokens issuedTokens
	require.NoError(t, json.NewDecoder(w.Body).Decode(&tokens))
	return tokens
}

// tokenPart decodes the header (0) or the claims (1) of a token.
func tokenPart(t *testing.T, token string, part int) map[string]any {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[part])
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	return decoded
}

// requireAccessToken checks everything token says: want is all its claims but
// the ones that differ each time. It returns its ID.
func requireAccessToken(
	t *testing.T, o *OAuthServer, token string, want map[string]any,
) (id string) {
	t.Helper()
	require.Equal(t, map[string]any{"alg": "ES256", "typ": "oauth+JWT"}, tokenPart(t, token, 0))

	claims := tokenPart(t, token, 1)
	id, _ = claims["jti"].(string)
	require.Len(t, id, len("xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"))
	issued, _ := claims["iat"].(float64)
	require.InDelta(t, time.Now().Unix(), issued, 5)
	expires, _ := claims["exp"].(float64)
	require.InDelta(t, issued+accessTokenLifetime.Seconds(), expires, 1)
	for _, claim := range []string{"jti", "iat", "exp"} {
		delete(claims, claim)
	}
	require.Equal(t, want, claims)

	info, ok, err := o.ValidateRaw(t.Context(), token)
	require.NoError(t, err)
	require.True(t, ok)
	var scopes []string
	for _, scope := range want["scp"].([]any) {
		scopes = append(scopes, scope.(string))
	}
	authorizer, _ := want["authorizer"].(string)
	clientID, _ := want["client_id"].(string)
	require.ElementsMatch(t, scopes, info.Scopes)
	info.Scopes = nil
	require.Equal(t, &authn.CredentialInfo{
		Subject:    syntax.DID(want["sub"].(string)),
		Method:     authn.ValidatorMethodOAuth,
		ExpiresAt:  time.Unix(int64(expires), 0).UTC(),
		Authorizer: syntax.DID(authorizer),
		ClientID:   clientID,
	}, info)
	return id
}

// A token says the same whether it is the first of a sign-in or a refreshed
// one.
func TestAccessTokenOfASignIn(t *testing.T) {
	const person, group = "did:plc:person", "did:plc:group"
	org := mcpTestBase + "/did:plc:org"

	for name, tt := range map[string]struct {
		door     Door
		resource string
		approval Approval
		want     map[string]any
	}{
		"a person": {
			ATProto, "", Approval{Subject: person, Scopes: []string{"atproto"}},
			map[string]any{"sub": person, "aud": []any{}, "scp": []any{"atproto"}},
		},
		"a person, for an org's MCP server": {
			MCP, org, Approval{Subject: person, Scopes: []string{"atproto"}},
			map[string]any{"sub": person, "aud": []any{org}, "scp": []any{"atproto"}},
		},
		"a group": {
			ATProto, "",
			Approval{Subject: group, Authorizer: person, Scopes: []string{"atproto"}},
			map[string]any{
				"sub": group, "authorizer": person, "aud": []any{}, "scp": []any{"atproto"},
			},
		},
		"a group, for the MCP server": {
			MCP, "", Approval{Subject: group, Authorizer: person, Scopes: []string{"atproto"}},
			map[string]any{
				"sub": group, "authorizer": person,
				"aud": []any{mcpTestBase}, "scp": []any{"atproto"},
			},
		},
		"no scopes": {
			ATProto, "", Approval{Subject: person},
			map[string]any{"sub": person, "aud": []any{}, "scp": []any{}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := newTestServer(t)
			params := newRequestForm()
			params.Set("resource", tt.resource)
			req, err := o.OpenRequest(t.Context(), tt.door, params)
			require.NoError(t, err)
			answer, err := o.Approve(t.Context(), req, tt.approval)
			require.NoError(t, err)
			loc, err := url.Parse(answer.Location)
			require.NoError(t, err)

			clientID := params.Get("client_id")
			tokens := requestTokens(t, o, url.Values{
				"grant_type": {"authorization_code"}, "client_id": {clientID},
				"code": {loc.Query().Get("code")}, "code_verifier": {testVerifier},
				"redirect_uri": {params.Get("redirect_uri")},
			})
			if tt.approval.Authorizer != "" {
				tt.want["client_id"] = clientID
			}
			ids := map[string]bool{}
			// The first token and two refreshed ones.
			for range 3 {
				require.Equal(t, tt.approval.Subject.String(), tokens.Subject)
				id := requireAccessToken(t, o, tokens.Access, tt.want)
				require.NotContains(t, ids, id)
				ids[id] = true
				tokens = requestTokens(t, o, url.Values{
					"grant_type": {"refresh_token"}, "client_id": {clientID},
					"refresh_token": {tokens.Refresh},
				})
			}
		})
	}
}

// documents answers requests for the URLs it holds.
type documents map[string]any

func (d documents) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	document, ok := d[req.URL.String()]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return w.Result(), nil
	}
	if err := json.NewEncoder(w).Encode(document); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

func TestAccessTokenOfAService(t *testing.T) {
	const (
		service  = "https://service.example/client-metadata.json"
		subject  = "did:web:service.example"
		grantJWT = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	o := newTestServer(t, WithOutboundClient(&http.Client{Transport: documents{
		service: map[string]any{
			"client_id": service, "scope": "atproto mcp", "grant_types": []string{grantJWT},
			"jwks": jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
				{Key: key.Public(), KeyID: "key-1", Use: "sig"},
			}},
		},
	}}))
	o.storage.approvedJwtBearerClients = NewJWTBearerStore(service)
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithHeader("kid", "key-1"),
	)
	require.NoError(t, err)

	for name, tt := range map[string]struct {
		audience jwt.Audience
		scope    string
		want     map[string]any
	}{
		"for pear": {
			jwt.Audience{testIssuer}, "atproto",
			map[string]any{"sub": subject, "aud": []any{testIssuer}, "scp": []any{"atproto"}},
		},
		"for the MCP server too": {
			jwt.Audience{testIssuer, mcpTestBase}, "atproto mcp",
			map[string]any{
				"sub": subject, "aud": []any{testIssuer, mcpTestBase},
				"scp": []any{"atproto", "mcp"},
			},
		},
		"no scopes": {
			jwt.Audience{testIssuer}, "",
			map[string]any{"sub": subject, "aud": []any{testIssuer}, "scp": []any{}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			assertion, err := jwt.Signed(signer).Claims(jwt.Claims{
				Issuer: service, Subject: subject, Audience: tt.audience, ID: name,
				IssuedAt: jwt.NewNumericDate(time.Now()),
				Expiry:   jwt.NewNumericDate(time.Now().Add(time.Minute)),
			}).CompactSerialize()
			require.NoError(t, err)
			tokens := requestTokens(t, o, url.Values{
				"grant_type": {grantJWT}, "assertion": {assertion}, "scope": {tt.scope},
			})
			require.Equal(t, subject, tokens.Subject)
			require.Empty(t, tokens.Refresh)
			// The client in pkg/oauthclient sends proofs.
			require.Equal(t, "DPoP", tokens.Type)
			requireAccessToken(t, o, tokens.Access, tt.want)
		})
	}
}

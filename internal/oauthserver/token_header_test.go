package oauthserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v3"
	"github.com/go-jose/go-jose/v3/jwt"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/signedtoken"
)

const testPerson = "did:web:example.did.com"

// signAccessToken signs claims as the servers of these tests sign an access
// token, for testPerson and the MCP endpoint unless claims say otherwise.
func signAccessToken(t *testing.T, embedKey bool, claims map[string]any) string {
	t.Helper()
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), encrypt.TestKey)
	require.NoError(t, err)
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{EmbedJWK: embedKey}).WithType("oauth+JWT"),
	)
	require.NoError(t, err)
	all := map[string]any{
		"sub": testPerson, "aud": []string{"https://habitat.example/mcp"},
		"exp": time.Now().Add(time.Minute).Unix(),
	}
	maps.Copy(all, claims)
	token, err := jwt.Signed(signer).Claims(all).CompactSerialize()
	require.NoError(t, err)
	return token
}

// withAuthorization is a request with that header.
func withAuthorization(value string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/xrpc/x", http.NoBody)
	r.Header.Set("Authorization", value)
	return r
}

// Anyone can send an Authorization header, and go-jose decodes a key in a
// token's header while it parses the token.
func TestAccessTokenIsCheckedFirst(t *testing.T) {
	o := newTestServer(t)
	fine := signAccessToken(t, false, nil)
	require.Equal(t, []string{"https://habitat.example/mcp"}, o.TokenAudience(fine))
	// RFC 7235 allows more than one space.
	for _, scheme := range []string{"Bearer ", "DPoP ", "Bearer  ", "DPoP   "} {
		r := withAuthorization(scheme + fine)
		require.True(t, o.CanHandle(r))
		_, err := o.Authenticate(r)
		require.NoError(t, err)
		_, ok := o.Validate(httptest.NewRecorder(), r)
		require.True(t, ok)
	}

	for name, token := range map[string]string{
		"a key in the header": signAccessToken(t, true, nil),
		"too long": signAccessToken(t, false, map[string]any{
			"padding": strings.Repeat("x", signedtoken.MaxLength),
		}),
	} {
		t.Run(name, func(t *testing.T) {
			require.False(t, o.CanHandle(withAuthorization("Bearer "+token)))
			require.Nil(t, o.TokenAudience(token))

			// As for any token that can't be read.
			for _, token := range []string{token, "not a token"} {
				r := withAuthorization("Bearer " + token)
				_, err := o.Authenticate(r)
				require.ErrorIs(t, err, authn.ErrInvalidToken)
				w := httptest.NewRecorder()
				_, ok := o.Validate(w, r)
				require.False(t, ok)
				require.Equal(t, http.StatusUnauthorized, w.Code)
				require.Equal(t, `Bearer error="invalid_token"`, w.Header().Get("WWW-Authenticate"))
			}
			// A client may say which kind of token it sends.
			r := withAuthorization("Bearer " + token)
			r.Header.Set("Habitat-Auth-Method", "oauth")
			require.True(t, o.CanHandle(r))
		})
	}
}

// Nothing limits how many scopes an app asks for, and an access token names
// them all.
func TestAccessTokenWithManyScopes(t *testing.T) {
	o := newTestServer(t)
	var scopes []string
	for i := range 500 {
		scopes = append(
			scopes,
			fmt.Sprintf("repo:com.example.calendar.collection%d?action=create", i),
		)
	}
	token := signAccessToken(t, false, map[string]any{"scp": scopes})
	require.Greater(t, len(token), 32<<10)

	require.True(t, o.CanHandle(withAuthorization("DPoP "+token)))
	info, ok, err := o.ValidateRaw(t.Context(), token)
	require.NoError(t, err)
	require.True(t, ok)
	require.ElementsMatch(t, scopes, info.Scopes)
}

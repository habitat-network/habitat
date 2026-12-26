package oauthserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	jose "github.com/go-jose/go-jose/v3"
	"github.com/go-jose/go-jose/v3/jwt"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/signedtoken"
)

// Anyone can send an Authorization header, and go-jose decodes a key in a
// token's header while it parses the token.
func TestAccessTokenIsCheckedFirst(t *testing.T) {
	o := newTestServer(t)
	params := newRequestForm()
	form := codeForm(params.Get("client_id"), signIn(t, o, MCP, params))
	issued := requestTokens(t, o, form).Access

	// These are signed with pear's own key, so that nothing else is wrong with
	// them.
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), encrypt.TestKey)
	require.NoError(t, err)
	sign := func(embedKey bool, more map[string]any) string {
		signer, err := jose.NewSigner(
			jose.SigningKey{Algorithm: jose.ES256, Key: key},
			(&jose.SignerOptions{EmbedJWK: embedKey}).WithType("oauth+JWT"),
		)
		require.NoError(t, err)
		claims := tokenPart(t, issued, 1)
		maps.Copy(claims, more)
		token, err := jwt.Signed(signer).Claims(claims).CompactSerialize()
		require.NoError(t, err)
		return token
	}
	request := func(token string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/xrpc/x", http.NoBody)
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}

	for _, fine := range []string{issued, sign(false, nil)} {
		require.True(t, o.CanHandle(request(fine)))
		_, err := o.Authenticate(request(fine))
		require.NoError(t, err)
		require.Equal(t, []string{mcpTestBase}, o.TokenAudience(fine))
	}
	// RFC 7235 allows more than one space.
	for _, scheme := range []string{"Bearer  ", "DPoP   "} {
		r := request("")
		r.Header.Set("Authorization", scheme+issued)
		require.True(t, o.CanHandle(r), scheme)
		_, err := o.Authenticate(r)
		require.NoError(t, err, scheme)
		_, ok := o.Validate(httptest.NewRecorder(), r)
		require.True(t, ok, scheme)
	}
	for name, token := range map[string]string{
		"a key in the header": sign(true, nil),
		"too long": sign(false, map[string]any{
			"padding": strings.Repeat("x", signedtoken.MaxLength),
		}),
	} {
		t.Run(name, func(t *testing.T) {
			require.False(t, o.CanHandle(request(token)))
			require.Nil(t, o.TokenAudience(token))

			// As for any token that can't be read.
			for _, token := range []string{token, "not a token"} {
				_, err := o.Authenticate(request(token))
				require.ErrorIs(t, err, authn.ErrInvalidToken)
				w := httptest.NewRecorder()
				_, ok := o.Validate(w, request(token))
				require.False(t, ok)
				require.Equal(t, http.StatusUnauthorized, w.Code)
				require.Equal(t, `Bearer error="invalid_token"`, w.Header().Get("WWW-Authenticate"))
			}
			// A client may say which kind of token it sends.
			r := request(token)
			r.Header.Set("Habitat-Auth-Method", "oauth")
			require.True(t, o.CanHandle(r))
		})
	}
}

// Nothing limits how many scopes an app asks for, and an access token names
// them all.
func TestAccessTokenWithManyScopes(t *testing.T) {
	o := newTestServer(t)
	scopes := []string{"atproto"}
	for i := range 500 {
		scopes = append(
			scopes,
			fmt.Sprintf("repo:com.example.calendar.collection%d?action=create", i),
		)
	}
	params := newRequestForm()
	params.Set("client_id", "http://localhost/?"+url.Values{
		"redirect_uri": {params.Get("redirect_uri")}, "scope": {strings.Join(scopes, " ")},
	}.Encode())
	params.Set("scope", strings.Join(scopes, " "))
	form := codeForm(params.Get("client_id"), signIn(t, o, ATProto, params))
	token := requestTokens(t, o, form).Access
	require.Greater(t, len(token), 32<<10)

	r := httptest.NewRequest(http.MethodGet, "/xrpc/x", http.NoBody)
	r.Header.Set("Authorization", "DPoP "+token)
	require.True(t, o.CanHandle(r))
	info, ok, err := o.ValidateRaw(t.Context(), token)
	require.NoError(t, err)
	require.True(t, ok)
	require.ElementsMatch(t, scopes, info.Scopes)
}

package oauthserver

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v3"
	"github.com/go-jose/go-jose/v3/jwt"
	"github.com/stretchr/testify/require"
)

// rsaJWK is an RSA key of size bits, as a client publishes it. Nothing can sign
// with it.
func rsaJWK(t *testing.T, id string, bits int) map[string]any {
	t.Helper()
	top := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	n, err := rand.Int(rand.Reader, top)
	require.NoError(t, err)
	n.Add(n, top).SetBit(n, 0, 1)
	require.Equal(t, bits, n.BitLen())
	return map[string]any{
		"kty": "RSA", "kid": id, "use": "sig", "e": "AQAB",
		"n": base64.RawURLEncoding.EncodeToString(n.Bytes()),
	}
}

// asJWK is key as a client publishes it.
func asJWK(t *testing.T, key jose.JSONWebKey) map[string]any {
	t.Helper()
	raw, err := key.MarshalJSON()
	require.NoError(t, err)
	var jwk map[string]any
	require.NoError(t, json.Unmarshal(raw, &jwk))
	return jwk
}

// Checking one signature with a huge RSA key takes seconds, and so does only
// decoding a private one, since go-jose checks it. Neither reaches fosite, nor
// signingKey, which ask the same fetcher.
func TestCostlyKeysAreLeftOut(t *testing.T) {
	small, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	signer := newClientKey(t, "ec")
	zeros := rsaJWK(t, "zeros", 8192)
	zeros["n"] = "AAAA" + zeros["n"].(string)
	padded := rsaJWK(t, "padded", 8192)
	padded["n"] = padded["n"].(string) + "=="
	document := map[string]any{"keys": []any{
		rsaJWK(t, "largest", 8192), rsaJWK(t, "too-large", 8193), rsaJWK(t, "huge", 1<<17),
		zeros, padded,
		asJWK(t, jose.JSONWebKey{Key: small.Public(), KeyID: "rsa", Use: "sig"}),
		asJWK(t, jose.JSONWebKey{Key: small, KeyID: "rsa-private", Use: "sig"}),
		asJWK(t, jose.JSONWebKey{Key: signer.key.Public(), KeyID: "ec", Use: "sig"}),
		asJWK(t, jose.JSONWebKey{Key: signer.key, KeyID: "ec-private", Use: "sig"}),
	}}
	docs := documents{"/jwks.json": document, signingKeysURI: document}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewEncoder(w).Encode(docs[r.URL.Path]))
	}))
	t.Cleanup(web.Close)

	for name, tt := range map[string]struct {
		o   *OAuthServer
		uri string
	}{
		"a server as it comes": {newTestServer(t), web.URL + "/jwks.json"},
		"with an outbound client": {
			newTestServer(t, WithOutboundClient(&http.Client{Transport: docs})), signingKeysURI,
		},
	} {
		t.Run(name, func(t *testing.T) {
			fetcher := tt.o.config.GetJWKSFetcherStrategy(t.Context())
			for _, ignoreCache := range []bool{false, false, true} {
				set, err := fetcher.Resolve(t.Context(), tt.uri, ignoreCache)
				require.NoError(t, err)
				var ids []string
				for _, key := range set.Keys {
					ids = append(ids, key.KeyID)
				}
				require.Equal(t, []string{"largest", "zeros", "padded", "rsa", "ec"}, ids)
			}
		})
	}
}

func TestUnreadableKeySets(t *testing.T) {
	for name, body := range map[string]string{
		"not JSON": "<html>", "cut off": `{"keys":[`, "keys are no list": `{"keys":5}`,
		"larger than allowed": `{"keys":[` + strings.Repeat(" ", 256<<10) + `]}`,
	} {
		t.Run(name, func(t *testing.T) {
			asked := 0
			o := newTestServer(t, WithOutboundClient(&http.Client{
				Transport: roundTripper(func(*http.Request) (*http.Response, error) {
					asked++
					w := httptest.NewRecorder()
					_, err := w.WriteString(body)
					return w.Result(), err
				}),
			}))
			_, err := o.config.GetJWKSFetcherStrategy(t.Context()).
				Resolve(t.Context(), signingKeysURI, false)
			require.ErrorContains(t, err, "server_error")
			require.Equal(t, 1, asked, "asking again won't help")
		})
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// signedBy is form with an assertion by key of its client, which says it was
// signed as alg by the key with id.
func signedBy(
	t *testing.T, form url.Values, key any, alg jose.SignatureAlgorithm, id string,
) url.Values {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: key},
		(&jose.SignerOptions{}).WithHeader("kid", id))
	require.NoError(t, err)
	clientID := form.Get("client_id")
	assertion, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": clientID, "sub": clientID, "aud": testIssuer, "jti": rand.Text(),
		"exp": time.Now().Add(time.Minute).Unix(),
	}).CompactSerialize()
	require.NoError(t, err)
	return signedForm(form, assertion)
}

func TestClientWithRSAKey(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 4096)
	require.NoError(t, err)
	doc := signingDocument(signingClientID)
	delete(doc, "jwks")
	doc["jwks_uri"] = signingKeysURI
	doc["token_endpoint_auth_signing_alg"] = "RS256"
	o := newTestServer(t, WithOutboundClient(&http.Client{Transport: documents{
		signingClientID: doc,
		signingKeysURI: map[string]any{"keys": []any{
			rsaJWK(t, "huge", 16384),
			asJWK(t, jose.JSONWebKey{Key: key.Public(), KeyID: "rsa", Use: "sig"}),
		}},
	}}))

	w := postPAR(t, o, signedBy(t, signingRequest(signingClientID), key, jose.RS256, "huge"))
	requireOAuthError(t, w, http.StatusUnauthorized, "invalid_client")
	require.NotContains(t, w.Body.String(), "integrity", "a signature was checked")

	pushRequest(t, o, signedBy(t, signingRequest(signingClientID), key, jose.RS256, "rsa"))
	tokens := requestTokens(t, o,
		signedBy(t, newCodeForm(t, o, signingClientID), key, jose.RS256, "rsa"))
	requestTokens(t, o, signedBy(
		t, refreshForm(signingClientID, tokens.Refresh), key, jose.RS256, "rsa",
	))
}

// go-jose decodes a key in a token's header while it parses the token, before
// anything is known about who sent it, and that is as costly as for a published
// one. No client puts one there.
func TestCostlyTokensAreNotParsed(t *testing.T) {
	key := newClientKey(t, "key-1")
	o := newSigningServer(t, key)
	// Each is signed right, so that nothing else is wrong with it.
	token := func(t *testing.T, opts jose.SignerOptions, claims map[string]any) string {
		t.Helper()
		all := map[string]any{
			"iss": signingClientID, "sub": signingClientID, "aud": testIssuer,
			"jti": rand.Text(), "iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Minute).Unix(),
		}
		for name, value := range claims {
			all[name] = value
		}
		signer, err := jose.NewSigner(
			jose.SigningKey{
				Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: key.key, KeyID: key.id},
			}, &opts,
		)
		require.NoError(t, err)
		raw, err := jwt.Signed(signer).Claims(all).CompactSerialize()
		require.NoError(t, err)
		return raw
	}
	service := map[string]any{"sub": testService}

	for name, make := range map[string]func(t *testing.T, claims map[string]any) string{
		"a key in the header": func(t *testing.T, claims map[string]any) string {
			return token(t, jose.SignerOptions{EmbedJWK: true}, claims)
		},
		"very long": func(t *testing.T, claims map[string]any) string {
			long := map[string]any{"padding": strings.Repeat("x", maxTokenLength)}
			for name, value := range claims {
				long[name] = value
			}
			return token(t, jose.SignerOptions{}, long)
		},
		"JSON instead of a compact token": func(t *testing.T, claims map[string]any) string {
			parts := strings.Split(token(t, jose.SignerOptions{}, claims), ".")
			raw, err := json.Marshal(map[string]any{
				"protected": parts[0], "payload": parts[1], "signature": parts[2],
			})
			require.NoError(t, err)
			return string(raw)
		},
	} {
		t.Run(name, func(t *testing.T) {
			refused := func(w *httptest.ResponseRecorder, status int, want string) {
				t.Helper()
				requireOAuthError(t, w, status, want)
				require.Contains(t, w.Body.String(), "must be a compact JWT")
			}
			refused(postToken(t, o, signedForm(newCodeForm(t, o, signingClientID), make(t, nil))),
				http.StatusUnauthorized, "invalid_client")
			refused(postPAR(t, o, signedForm(signingRequest(signingClientID), make(t, nil))),
				http.StatusUnauthorized, "invalid_client")
			refused(postToken(t, o, bearerForm(make(t, service))),
				http.StatusBadRequest, "invalid_grant")
			refused(postToken(t, o, signedForm(
				bearerForm(token(t, jose.SignerOptions{}, service)), make(t, nil),
			)), http.StatusUnauthorized, "invalid_client")

			// OpenID's request object, which fosite reads at the scope openid.
			params := signingRequest(signingClientID)
			params.Set("scope", "atproto openid")
			params.Set("request", make(t, nil))
			refused(postPAR(t, o, key.signed(t, params)),
				http.StatusBadRequest, "invalid_request_object")
			for _, door := range []Door{ATProto, MCP} {
				_, err := o.OpenRequest(t.Context(), door, params)
				require.ErrorContains(t, err, "invalid_request_object")
			}
		})
	}
}

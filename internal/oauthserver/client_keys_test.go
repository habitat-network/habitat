package oauthserver

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v3"
	"github.com/go-jose/go-jose/v3/jwt"
	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/signedtoken"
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

// Neither RSA keys that are too large nor private keys reach fosite, nor
// signingKey, which asks the same fetcher.
func TestUnusableKeysAreLeftOut(t *testing.T) {
	small, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	signer := newClientKey(t, "ec")
	zeros := rsaJWK(t, "zeros", 8192)
	zeros["n"] = "AAAA" + zeros["n"].(string)
	padded := rsaJWK(t, "padded", 8192)
	padded["n"] = padded["n"].(string) + "=="
	document := map[string]any{"keys": []any{
		rsaJWK(t, "largest", 8192), rsaJWK(t, "too-large", 8193), rsaJWK(t, "larger", 16384),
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
	for name, tt := range map[string]struct{ body, cause string }{
		"not JSON":         {"<html>", "invalid character '<'"},
		"cut off":          {`{"keys":[`, "unexpected EOF"},
		"keys are no list": {`{"keys":5}`, "cannot unmarshal number"},
		"larger than allowed": {
			`{"keys":[` + strings.Repeat(" ", 256<<10) + `]}`, "too large",
		},
	} {
		t.Run(name, func(t *testing.T) {
			asked, closed := 0, 0
			o := newTestServer(t, WithOutboundClient(&http.Client{
				Transport: roundTripper(func(*http.Request) (*http.Response, error) {
					asked++
					return keySetResponse(tt.body, &closed), nil
				}),
			}))
			_, err := o.config.GetJWKSFetcherStrategy(t.Context()).
				Resolve(t.Context(), signingKeysURI, false)
			require.ErrorContains(t, err, "server_error")
			require.Equal(t, 1, asked, "asking again won't help")
			require.Equal(t, 1, closed)
			// logError logs this.
			rfcErr, ok := errors.AsType[*fosite.RFC6749Error](err)
			require.True(t, ok)
			require.Contains(t, rfcErr.Debug(), tt.cause)
		})
	}
}

// A connection is kept, and the fetch traced as going on, until the body is
// closed.
func TestKeySetBodyIsClosed(t *testing.T) {
	closed := 0
	o := newTestServer(t, WithOutboundClient(&http.Client{
		Transport: roundTripper(func(*http.Request) (*http.Response, error) {
			return keySetResponse(`{"keys":[]}`, &closed), nil
		}),
	}))
	_, err := o.config.GetJWKSFetcherStrategy(t.Context()).
		Resolve(t.Context(), signingKeysURI, false)
	require.NoError(t, err)
	require.Equal(t, 1, closed)
}

// keySetResponse has body, and adds one to closed when that is closed.
func keySetResponse(body string, closed *int) *http.Response {
	w := httptest.NewRecorder()
	w.Body.WriteString(body)
	resp := w.Result()
	resp.Body = &countedBody{resp.Body, closed}
	return resp
}

type countedBody struct {
	io.ReadCloser
	closed *int
}

func (b *countedBody) Close() error {
	*b.closed++
	return b.ReadCloser.Close()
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
			rsaJWK(t, "too-large", 16384),
			asJWK(t, jose.JSONWebKey{Key: key.Public(), KeyID: "rsa", Use: "sig"}),
		}},
	}}))

	w := postPAR(t, o, signedBy(t, signingRequest(signingClientID), key, jose.RS256, "too-large"))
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
// anything is known about who sent it. No client puts one there.
func TestUnsuitableTokensAreRefused(t *testing.T) {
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

	for encoding, encode := range bodyEncodings {
		t.Run("fine as "+encoding, func(t *testing.T) {
			w := postBody(t, o.HandlePAR, "/", encode,
				key.signed(t, signingRequest(signingClientID)))
			require.Equal(t, http.StatusCreated, w.Code, w.Body)
			tokensOf(t, postBody(t, o.HandleToken, "/", encode,
				key.signed(t, newCodeForm(t, o, signingClientID))))
		})
	}

	for name, make := range map[string]func(t *testing.T, claims map[string]any) string{
		"a key in the header": func(t *testing.T, claims map[string]any) string {
			return token(t, jose.SignerOptions{EmbedJWK: true}, claims)
		},
		"very long": func(t *testing.T, claims map[string]any) string {
			long := map[string]any{"padding": strings.Repeat("x", signedtoken.MaxLength)}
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
			refused := func(
				t *testing.T, w *httptest.ResponseRecorder, status int, want string,
			) {
				t.Helper()
				requireOAuthError(t, w, status, want)
				require.Contains(t, w.Body.String(), "must be a compact JWT")
			}
			for encoding, encode := range bodyEncodings {
				t.Run(encoding, func(t *testing.T) {
					refused(t, postBody(t, o.HandleToken, "/", encode, signedForm(
						newCodeForm(t, o, signingClientID), make(t, nil),
					)), http.StatusUnauthorized, "invalid_client")
					refused(t, postBody(t, o.HandlePAR, "/", encode, signedForm(
						signingRequest(signingClientID), make(t, nil),
					)), http.StatusUnauthorized, "invalid_client")
					if encoding == "JSON" {
						return // which has no field for the others
					}

					refused(
						t,
						postBody(t, o.HandleToken, "/", encode, bearerForm(make(t, service))),
						http.StatusBadRequest,
						"invalid_grant",
					)
					refused(t, postBody(t, o.HandleToken, "/", encode, signedForm(
						bearerForm(token(t, jose.SignerOptions{}, service)), make(t, nil),
					)), http.StatusUnauthorized, "invalid_client")
					// OpenID's request object. fosite reads it only at the scope openid,
					// but one that is no good is refused without.
					for _, scope := range []string{"atproto openid", "atproto"} {
						params := signingRequest(signingClientID)
						params.Set("scope", scope)
						// fosite also reads it from the URL.
						target := "/?" + url.Values{"request": {make(t, nil)}}.Encode()
						refused(t, postBody(t, o.HandlePAR, target, encode, key.signed(t, params)),
							http.StatusBadRequest, "invalid_request_object")
						params.Set("request", make(t, nil))
						refused(t, postBody(t, o.HandlePAR, "/", encode, key.signed(t, params)),
							http.StatusBadRequest, "invalid_request_object")
					}
				})
			}

			params := signingRequest(signingClientID)
			params.Set("scope", "atproto openid")
			params.Set("request", make(t, nil))
			for _, door := range []Door{ATProto, MCP} {
				_, err := o.OpenRequest(t.Context(), door, params)
				requireUnsuitable(t, err)
				// A saved one is no better.
				_, err = o.ReplayRequest(t.Context(), door, params)
				requireUnsuitable(t, err)
			}
		})
	}
}

// requireUnsuitable checks that err is the answer to an unsuitable request object.
func requireUnsuitable(t *testing.T, err error) {
	t.Helper()
	require.ErrorIs(t, err, fosite.ErrInvalidRequestObject)
	require.Contains(t, fosite.ErrorToRFC6749Error(err).HintField, "must be a compact JWT")
}

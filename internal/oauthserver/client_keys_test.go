package oauthserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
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

const (
	signingClientID = "https://client.example/client-metadata.json"
	signingKeysURI  = "https://client.example/jwks.json"
)

// documents answers a request for one of its URLs with the document there.
type documents map[string]any

func (d documents) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	document, ok := d[r.URL.String()]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
	} else if err := json.NewEncoder(w).Encode(document); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

// rsaJWK is an RSA key of size bits, as a client publishes it. Nothing can sign
// with it.
func rsaJWK(t *testing.T, id string, bits int) map[string]string {
	t.Helper()
	top := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	n, err := rand.Int(rand.Reader, top)
	require.NoError(t, err)
	n.Add(n, top).SetBit(n, 0, 1)
	require.Equal(t, bits, n.BitLen())
	return map[string]string{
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

// Neither RSA keys that are too large nor private keys reach fosite.
func TestUnusableKeysAreLeftOut(t *testing.T) {
	small, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	zeros := rsaJWK(t, "zeros", 8192)
	zeros["n"] = "AAAA" + zeros["n"]
	padded := rsaJWK(t, "padded", 8192)
	padded["n"] += "=="
	document := map[string]any{"keys": []any{
		rsaJWK(t, "largest", 8192), rsaJWK(t, "too-large", 8193), rsaJWK(t, "larger", 16384),
		zeros, padded,
		asJWK(t, jose.JSONWebKey{Key: small.Public(), KeyID: "rsa", Use: "sig"}),
		asJWK(t, jose.JSONWebKey{Key: small, KeyID: "rsa-private", Use: "sig"}),
		asJWK(t, jose.JSONWebKey{Key: signer.Public(), KeyID: "ec", Use: "sig"}),
		asJWK(t, jose.JSONWebKey{Key: signer, KeyID: "ec-private", Use: "sig"}),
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
		"a server as it comes": {newBrowserFixture(t).o, web.URL + "/jwks.json"},
		"with an outbound client": {
			newBrowserFixture(t, WithOutboundClient(&http.Client{Transport: docs})).o, signingKeysURI,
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
			o := newBrowserFixture(t, WithOutboundClient(&http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					asked++
					return keySetResponse(tt.body, &closed), nil
				}),
			})).o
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
	o := newBrowserFixture(t, WithOutboundClient(&http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return keySetResponse(`{"keys":[]}`, &closed), nil
		}),
	})).o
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// signingDocument is the document of a client that signs its requests with alg,
// and publishes its keys at a URL.
func signingDocument(alg jose.SignatureAlgorithm) map[string]any {
	return map[string]any{
		"client_id":                       signingClientID,
		"application_type":                "native",
		"scope":                           "atproto",
		"redirect_uris":                   []string{"http://127.0.0.1/callback"},
		"grant_types":                     []string{"authorization_code", "refresh_token"},
		"response_types":                  []string{"code"},
		"dpop_bound_access_tokens":        true,
		"token_endpoint_auth_method":      "private_key_jwt",
		"token_endpoint_auth_signing_alg": alg,
		"jwks_uri":                        signingKeysURI,
	}
}

// newSigningServer is a server with one client, which published document, and
// keys at signingKeysURI.
func newSigningServer(t *testing.T, document map[string]any, keys any) browserFixture {
	t.Helper()
	return newBrowserFixture(t, WithOutboundClient(&http.Client{Transport: documents{
		signingClientID: document, signingKeysURI: keys,
	}}))
}

// assertion is an assertion of the client about itself, that says the key with
// id signed it. claims replace its own.
func assertion(
	t *testing.T, key any, alg jose.SignatureAlgorithm, id string, embedKey bool,
	claims map[string]any,
) string {
	t.Helper()
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: alg, Key: jose.JSONWebKey{Key: key, KeyID: id}},
		&jose.SignerOptions{EmbedJWK: embedKey},
	)
	require.NoError(t, err)
	all := map[string]any{
		"iss": signingClientID, "sub": signingClientID, "aud": "https://habitat.example",
		"jti": rand.Text(), "iat": time.Now().Unix(),
		"exp": time.Now().Add(time.Minute).Unix(),
	}
	maps.Copy(all, claims)
	signed, err := jwt.Signed(signer).Claims(all).CompactSerialize()
	require.NoError(t, err)
	return signed
}

// signedForm is form with a client assertion.
func signedForm(form url.Values, assertion string) url.Values {
	form = maps.Clone(form)
	form.Set("client_assertion", assertion)
	form.Set("client_assertion_type", assertionJWTBearer)
	return form
}

// signingRequest is an authorization request of the client.
func signingRequest(scope string) url.Values {
	return url.Values{
		"client_id": {signingClientID}, "redirect_uri": {"http://127.0.0.1/callback"},
		"response_type": {"code"}, "scope": {scope}, "state": {"state-aaaa"},
		"code_challenge": {strings.Repeat("x", 43)}, "code_challenge_method": {"S256"},
	}
}

// codeForm exchanges a code that doesn't exist, which fosite only finds out once
// it has accepted the client.
func codeForm() url.Values {
	return url.Values{
		"client_id": {signingClientID}, "grant_type": {"authorization_code"},
		"code": {"unknown"}, "redirect_uri": {"http://127.0.0.1/callback"},
	}
}

func TestClientWithRSAKey(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 4096)
	require.NoError(t, err)
	o := newSigningServer(t, signingDocument(jose.RS256), map[string]any{"keys": []any{
		rsaJWK(t, "too-large", 16384),
		asJWK(t, jose.JSONWebKey{Key: key.Public(), KeyID: "rsa", Use: "sig"}),
	}}).o
	form := bodyEncodings["urlencoded"]
	signed := func(form url.Values, id string) url.Values {
		return signedForm(form, assertion(t, key, jose.RS256, id, false, nil))
	}

	w := postBody(t, o.HandlePAR, "/", form, signed(signingRequest("atproto"), "too-large"))
	requireOAuthError(t, w, http.StatusUnauthorized, "invalid_client")
	require.NotContains(t, w.Body.String(), "integrity", "a signature was checked")

	w = postBody(t, o.HandlePAR, "/", form, signed(signingRequest("atproto"), "rsa"))
	require.Equal(t, http.StatusCreated, w.Code, w.Body)
	w = postBody(t, o.HandleToken, "/", form, signed(codeForm(), "rsa"))
	requireOAuthError(t, w, http.StatusBadRequest, "invalid_grant")
}

// go-jose decodes a key in a token's header while it parses the token, before
// anything is known about who sent it. No client puts one there.
func TestUnsuitableTokensAreRefused(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	doc := signingDocument(jose.ES256)
	delete(doc, "jwks_uri") // a service's keys are only taken from its document
	doc["jwks"] = map[string]any{"keys": []any{
		asJWK(t, jose.JSONWebKey{Key: key.Public(), KeyID: "key-1", Use: "sig"}),
	}}
	f := newSigningServer(t, doc, nil)
	o := f.o
	o.storage.approvedJwtBearerClients = NewJWTBearerStore(signingClientID)
	b := newTestBrowser(t, f.srv)
	// Each is signed right, so that nothing else is wrong with it.
	token := func(embedKey bool, claims map[string]any) string {
		return assertion(t, key, jose.ES256, "key-1", embedKey, claims)
	}
	good := func() string { return token(false, nil) }
	bearerForm := func(assertion string) url.Values {
		return url.Values{"grant_type": {grantJWTBearer}, "assertion": {assertion}}
	}

	for encoding, encode := range bodyEncodings {
		t.Run("fine as "+encoding, func(t *testing.T) {
			w := postBody(t, o.HandlePAR, "/", encode,
				signedForm(signingRequest("atproto"), good()))
			require.Equal(t, http.StatusCreated, w.Code, w.Body)
			w = postBody(t, o.HandleToken, "/", encode, signedForm(codeForm(), good()))
			requireOAuthError(t, w, http.StatusBadRequest, "invalid_grant")
		})
	}

	parts := strings.Split(good(), ".")
	full, err := json.Marshal(map[string]any{
		"protected": parts[0], "payload": parts[1], "signature": parts[2],
	})
	require.NoError(t, err)
	for name, unsuitable := range map[string]string{
		"a key in the header": token(true, nil),
		"very long": token(false, map[string]any{
			"padding": strings.Repeat("x", signedtoken.MaxLength),
		}),
		"JSON instead of a compact token": string(full),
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
					refused(t, postBody(t, o.HandleToken, "/", encode,
						signedForm(codeForm(), unsuitable)),
						http.StatusUnauthorized, "invalid_client")
					refused(t, postBody(t, o.HandlePAR, "/", encode,
						signedForm(signingRequest("atproto"), unsuitable)),
						http.StatusUnauthorized, "invalid_client")
					if encoding == "JSON" {
						return // which has no field for the others
					}

					refused(t, postBody(t, o.HandleToken, "/", encode, bearerForm(unsuitable)),
						http.StatusBadRequest, "invalid_grant")
					// OpenID's request object. fosite reads it only at the scope openid,
					// but one that is no good is refused without.
					for _, scope := range []string{"atproto openid", "atproto"} {
						params := signedForm(signingRequest(scope), good())
						// fosite also reads it from the URL.
						target := "/?" + url.Values{"request": {unsuitable}}.Encode()
						refused(t, postBody(t, o.HandlePAR, target, encode, params),
							http.StatusBadRequest, "invalid_request_object")
						params.Set("request", unsuitable)
						refused(t, postBody(t, o.HandlePAR, "/", encode, params),
							http.StatusBadRequest, "invalid_request_object")
					}
				})
			}

			for _, path := range []string{"/oauth/authorize", MCPAuthorizePath} {
				params := signingRequest("atproto openid")
				params.Set("login_hint", testPerson)
				params.Set("request", unsuitable)
				res := b.get(path + "?" + params.Encode())
				require.Equal(t, http.StatusBadRequest, res.status, res.body)
				require.Contains(t, res.body, "invalid_request_object")
				require.Contains(t, res.body, "must be a compact JWT")
			}
		})
	}

	t.Run("a service's own, fine", func(t *testing.T) {
		w := postBody(t, o.HandleToken, "/", bodyEncodings["multipart"], bearerForm(good()))
		require.Equal(t, http.StatusOK, w.Code, w.Body)
	})
}

// Reading the form leaves what follows a multipart body, and fosite would parse
// that as another one.
func TestAuthorizeReadsNoMoreOfTheBody(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	params := signingRequest("atproto openid")
	params.Set("client_id", f.app.clientID())
	params.Set("redirect_uri", f.app.redirectURI())
	params.Set("login_hint", testPerson)
	const (
		ended  = "--x--\r\n"
		broken = "--x\r\nno header\r\n\r\n"
		field  = "--x\r\nContent-Disposition: form-data; name=request\r\n\r\nunchecked\r\n--x--\r\n"
	)
	// More than any of the readers buffers.
	gap := strings.Repeat("\r\n", 1<<15)

	for _, path := range []string{"/oauth/authorize", MCPAuthorizePath} {
		get := func(body string) landing {
			r := httptest.NewRequest(
				http.MethodGet, b.abs(path+"?"+params.Encode()), strings.NewReader(body),
			)
			r.Header.Set("Content-Type", "multipart/form-data; boundary=x")
			return b.do(r, false)
		}
		res := get(ended + gap + field)
		require.Equal(t, http.StatusBadRequest, res.status, res.body)
		require.Contains(t, res.body, "must be a compact JWT", "it was read, so it is checked")

		res = get(ended + gap + broken + gap + field)
		require.Equal(t, http.StatusSeeOther, res.status, res.body)
		require.Contains(t, res.header.Get("Location"), "error=invalid_scope")
	}
}

package oauthserver

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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
)

const (
	signingClientID = "https://client.example/client-metadata.json"
	anotherClientID = "https://another.example/client-metadata.json"
	signingKeysURI  = "https://client.example/jwks.json"
	testService     = "did:web:service.example"
)

// clientKey is a key a client signs with, published as id.
type clientKey struct {
	id  string
	key *ecdsa.PrivateKey
}

func newClientKey(t *testing.T, id string) clientKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return clientKey{id, key}
}

// as is the same key, published as id.
func (k clientKey) as(id string) clientKey { return clientKey{id, k.key} }

// keySet is what a client that signs with keys publishes.
func keySet(keys ...clientKey) *jose.JSONWebKeySet {
	var set jose.JSONWebKeySet
	for _, k := range keys {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: k.key.Public(), KeyID: k.id, Use: "sig"})
	}
	return &set
}

// thumbprint is how a session names k.
func (k clientKey) thumbprint(t *testing.T) string {
	t.Helper()
	sum, err := (&jose.JSONWebKey{Key: k.key.Public()}).Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(sum)
}

// assertion is an assertion of clientID about itself, named jti, that lasts a
// minute. claims replace its own.
func (k clientKey) assertion(
	t *testing.T, clientID, jti string, claims map[string]any,
) string {
	t.Helper()
	all := map[string]any{
		"iss": clientID, "sub": clientID, "aud": testIssuer, "jti": jti,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(),
	}
	maps.Copy(all, claims)
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: k.key},
		(&jose.SignerOptions{}).WithHeader("kid", k.id),
	)
	require.NoError(t, err)
	signed, err := jwt.Signed(signer).Claims(all).CompactSerialize()
	require.NoError(t, err)
	return signed
}

// signedForm is form with a client assertion.
func signedForm(form url.Values, assertion string) url.Values {
	form = maps.Clone(form)
	form.Set("client_assertion", assertion)
	form.Set("client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:jwt-bearer")
	return form
}

// signed is form with a new assertion of its client by k.
func (k clientKey) signed(t *testing.T, form url.Values) url.Values {
	t.Helper()
	return signedForm(form, k.assertion(t, form.Get("client_id"), rand.Text(), nil))
}

// signingDocument is the document of a client that signs its requests, with
// keys. It may also use the JWT bearer grant.
func signingDocument(clientID string, keys ...clientKey) map[string]any {
	return map[string]any{
		"client_id":        clientID,
		"application_type": "native",
		"scope":            "atproto",
		"redirect_uris":    []string{"http://127.0.0.1/callback"},
		"grant_types": []string{
			"authorization_code",
			"refresh_token",
			grantJWTBearer,
		},
		"response_types":                  []string{"code"},
		"dpop_bound_access_tokens":        true,
		"token_endpoint_auth_method":      "private_key_jwt",
		"token_endpoint_auth_signing_alg": "ES256",
		"jwks":                            keySet(keys...),
	}
}

// publish makes o read the documents anew.
func publish(o *OAuthServer, docs documents) {
	WithOutboundClient(&http.Client{Transport: docs})(o)
}

// newSigningServer is a server with two clients that sign with key, of which
// both may use the JWT bearer grant.
func newSigningServer(t *testing.T, key clientKey) *OAuthServer {
	t.Helper()
	o := newTestServer(t)
	publish(o, documents{
		signingClientID: signingDocument(signingClientID, key),
		anotherClientID: signingDocument(anotherClientID, key),
	})
	o.storage.approvedJwtBearerClients = NewJWTBearerStore(signingClientID, anotherClientID)
	return o
}

// signingRequest is an authorization request of clientID.
func signingRequest(clientID string) url.Values {
	params := newRequestForm()
	params.Set("client_id", clientID)
	return params
}

// newCodeForm signs somebody in to clientID, and returns the request that
// exchanges the code, still unsigned.
func newCodeForm(t *testing.T, o *OAuthServer, clientID string) url.Values {
	t.Helper()
	return codeForm(clientID, signIn(t, o, ATProto, signingRequest(clientID)))
}

// postPAR pushes the request form describes.
func postPAR(t *testing.T, o *OAuthServer, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/oauth/par", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.HandlePAR(w, r)
	return w
}

// requireOAuthError checks that w is the error want, and gives nothing away.
func requireOAuthError(
	t *testing.T, w *httptest.ResponseRecorder, status int, want string,
) {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body)
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, want, body["error"], w.Body)
	for _, private := range []string{
		"access_token", "refresh_token", "request_uri", "10.0.0.1", "keyval",
	} {
		require.NotContains(t, w.Body.String(), private)
	}
}

// requireUsed checks that the token endpoint refused an assertion it had seen.
func requireUsed(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	requireOAuthError(t, w, http.StatusBadRequest, "jti_known")
}

// claimsFail is a store that can't record that an assertion was used.
func claimsFail(o *OAuthServer) (repair func()) {
	kv := o.storage.kv
	o.storage.kv = hookedStore{kv, func(op, key string, _ time.Duration) error {
		if strings.HasPrefix(key, "jti/") {
			return errors.New("connection to 10.0.0.1 lost")
		}
		return nil
	}}
	return func() { o.storage.kv = kv }
}

func TestClientAssertionWorksOnce(t *testing.T) {
	key := newClientKey(t, "key-1")

	t.Run("at the token endpoint", func(t *testing.T) {
		o := newSigningServer(t, key)
		tokens := requestTokens(t, o, key.signed(t, newCodeForm(t, o, signingClientID)))
		once := key.assertion(t, signingClientID, "once", nil)
		tokens = requestTokens(t, o,
			signedForm(refreshForm(signingClientID, tokens.Refresh), once))

		requireUsed(t, postToken(t, o, signedForm(newCodeForm(t, o, signingClientID), once)))
		refresh := refreshForm(signingClientID, tokens.Refresh)
		requireUsed(t, postToken(t, o, signedForm(refresh, once)))
		// Another assertion with the name of that one is no better.
		requireUsed(t, postToken(t, o, signedForm(refresh,
			key.assertion(t, signingClientID, "once", map[string]any{"iat": 1}))))
		// Being refused used nothing up.
		requestTokens(t, o, key.signed(t, refresh))
	})
	t.Run("at PAR, then the token endpoint", func(t *testing.T) {
		o := newSigningServer(t, key)
		once := key.assertion(t, signingClientID, "once", nil)
		pushRequest(t, o, signedForm(signingRequest(signingClientID), once))
		requireUsed(t, postToken(t, o, signedForm(newCodeForm(t, o, signingClientID), once)))
	})
	t.Run("at the token endpoint, then PAR", func(t *testing.T) {
		o := newSigningServer(t, key)
		once := key.assertion(t, signingClientID, "once", nil)
		requestTokens(t, o, signedForm(newCodeForm(t, o, signingClientID), once))
		for _, grantType := range []string{"", grantJWTBearer} {
			form := signedForm(signingRequest(signingClientID), once)
			form.Set("grant_type", grantType) // means nothing here
			requireOAuthError(t, postPAR(t, o, form), http.StatusUnauthorized, "invalid_client")
		}
	})
	t.Run("two clients that chose the same name", func(t *testing.T) {
		o := newSigningServer(t, key)
		for _, clientID := range []string{signingClientID, anotherClientID} {
			requestTokens(t, o, signedForm(
				newCodeForm(t, o, clientID), key.assertion(t, clientID, "same", nil),
			))
		}
	})
	t.Run("a name of any length", func(t *testing.T) {
		o := newSigningServer(t, key)
		o.storage.kv = hookedStore{o.storage.kv, func(_, key string, _ time.Duration) error {
			require.LessOrEqual(t, len(key), 255, "Postgres refuses a longer key")
			return nil
		}}
		long := strings.Repeat("x", 10_000)
		for _, jti := range []string{long, long + "y"} {
			form := signedForm(
				newCodeForm(t, o, signingClientID), key.assertion(t, signingClientID, jti, nil),
			)
			requestTokens(t, o, form)
			requireUsed(t, postToken(t, o, form))
		}
	})
}

func TestClientAssertionAtOnce(t *testing.T) {
	key := newClientKey(t, "key-1")
	o := newSigningServer(t, key)
	tokens := requestTokens(t, o, key.signed(t, newCodeForm(t, o, signingClientID)))

	won, lost := atOnce(t, o,
		key.signed(t, refreshForm(signingClientID, tokens.Refresh)), "PutIfAbsent", "jti")
	requireUsed(t, lost)
	requestTokens(t, o, key.signed(t, refreshForm(signingClientID, won.Refresh)))
}

// An assertion that is refused can't keep the client from sending the right
// one under the same name.
func TestRefusedClientAssertionIsNotUsedUp(t *testing.T) {
	key, stranger := newClientKey(t, "key-1"), newClientKey(t, "key-1")
	for name, wrong := range map[string]string{
		"signature": stranger.assertion(t, signingClientID, "once", nil),
		"audience": key.assertion(t, signingClientID, "once",
			map[string]any{"aud": "https://another.example"}),
		"subject": key.assertion(t, signingClientID, "once",
			map[string]any{"sub": anotherClientID}),
		"expiry": key.assertion(t, signingClientID, "once",
			map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}),
	} {
		t.Run(name, func(t *testing.T) {
			o := newSigningServer(t, key)
			form := newCodeForm(t, o, signingClientID)
			w := postToken(t, o, signedForm(form, wrong))
			require.NotEqual(t, http.StatusOK, w.Code, w.Body)
			require.NotContains(t, w.Body.String(), "jti_known")
			require.NotContains(t, w.Body.String(), "access_token")
			requestTokens(t, o, signedForm(form, key.assertion(t, signingClientID, "once", nil)))
		})
	}
}

// If it can't be recorded that an assertion was used, no request gets through
// on it.
func TestUnrecordedAssertionIsAServerError(t *testing.T) {
	key := newClientKey(t, "key-1")
	o := newSigningServer(t, key)
	token := key.signed(t, newCodeForm(t, o, signingClientID))
	pushed := key.signed(t, signingRequest(signingClientID))
	bearer := bearerForm(bearerAssertion(t, key, signingClientID, "bearer"))
	both := key.signed(t, bearerForm(bearerAssertion(t, key, signingClientID, "both")))

	repair := claimsFail(o)
	for _, w := range []*httptest.ResponseRecorder{
		postToken(t, o, token), postPAR(t, o, pushed), postToken(t, o, bearer),
		postToken(t, o, both),
	} {
		requireOAuthError(t, w, http.StatusInternalServerError, "server_error")
	}
	repair()
	requestTokens(t, o, token)
	pushRequest(t, o, pushed)
	requestTokens(t, o, bearer)
	requestTokens(t, o, both)
}

// An assertion stays used for as long as it would be accepted.
func TestAssertionStaysUsedUntilItExpires(t *testing.T) {
	key := newClientKey(t, "key-1")
	now := time.Now().Unix()
	for name, tt := range map[string]struct {
		exp     any
		atLeast time.Duration
	}{
		"a minute":          {now + 60, time.Minute},
		"a fraction":        {float64(now) + 60.9, time.Minute},
		"a year":            {now + 365*24*60*60, 364 * 24 * time.Hour},
		"a thousand years":  {now + 1000*365*24*60*60, 50 * 365 * 24 * time.Hour},
		"beyond a duration": {int64(1) << 62, 50 * 365 * 24 * time.Hour},
		// fosite reads these as an assertion that doesn't expire.
		"zero":               {0, 50 * 365 * 24 * time.Hour},
		"less than a second": {0.5, 50 * 365 * 24 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			o := newSigningServer(t, key)
			form := newCodeForm(t, o, signingClientID)
			var lasts time.Duration
			o.storage.kv = hookedStore{
				o.storage.kv, func(op, key string, ttl time.Duration) error {
					if op == "PutIfAbsent" && strings.HasPrefix(key, "jti/") {
						lasts = ttl
					}
					return nil
				},
			}
			form = signedForm(form, key.assertion(
				t, signingClientID, "once", map[string]any{"exp": tt.exp},
			))
			requestTokens(t, o, form)
			// Another server's clock may be a little behind.
			require.Greater(t, lasts, tt.atLeast+10*time.Second)
			requireUsed(t, postToken(t, o, form))
		})
	}

	t.Run("already past", func(t *testing.T) {
		for _, exp := range []float64{-1e300, -1, 0, float64(now) - 1e6, float64(now), 1e300} {
			lasts := claimLifetime(exp)
			require.Greater(t, lasts, 10*time.Second, exp)
			require.Less(t, lasts, 101*365*24*time.Hour, exp)
		}
	})
}

// bearerAssertion is what the service clientID signs to get tokens for
// testService.
func bearerAssertion(t *testing.T, key clientKey, clientID, jti string) string {
	t.Helper()
	return key.assertion(t, clientID, jti, map[string]any{"sub": testService})
}

// bearerForm is a request for tokens with a JWT bearer assertion.
func bearerForm(assertion string) url.Values {
	return url.Values{
		"grant_type": {grantJWTBearer}, "assertion": {assertion}, "client_id": {signingClientID},
	}
}

func TestJWTBearerAssertionWorksOnce(t *testing.T) {
	key, stranger := newClientKey(t, "key-1"), newClientKey(t, "key-1")
	o := newSigningServer(t, key)
	once := bearerForm(bearerAssertion(t, key, signingClientID, "once"))

	// Neither of these is the service's word.
	wrong := bearerForm(bearerAssertion(t, stranger, signingClientID, "once"))
	requireOAuthError(t, postToken(t, o, wrong), http.StatusBadRequest, "invalid_grant")
	wrong = bearerForm(key.assertion(t, signingClientID, "once", map[string]any{
		"sub": testService, "aud": "https://another.example",
	}))
	requireOAuthError(t, postToken(t, o, wrong), http.StatusBadRequest, "invalid_grant")

	require.Equal(t, testService, requestTokens(t, o, once).Subject)
	requireUsed(t, postToken(t, o, once))
	once.Del("client_id")
	requireUsed(t, postToken(t, o, once))
	// Another service may choose the same name.
	requestTokens(t, o, bearerForm(bearerAssertion(t, key, anotherClientID, "once")))
}

// A JWT bearer request needs no client assertion. If it has one all the same,
// both must be good, and neither is used up by a request refused for the other.
func TestJWTBearerWithAClientAssertion(t *testing.T) {
	key, stranger := newClientKey(t, "key-1"), newClientKey(t, "key-1")
	bearer := bearerForm(bearerAssertion(t, key, signingClientID, "bearer"))
	client := key.assertion(t, signingClientID, "client", nil)

	t.Run("both good", func(t *testing.T) {
		o := newSigningServer(t, key)
		requestTokens(t, o, signedForm(bearer, client))
		requireUsed(t, postToken(t, o, bearer))
		requireUsed(t, postToken(t, o, signedForm(newCodeForm(t, o, signingClientID), client)))
	})
	t.Run("one for both", func(t *testing.T) {
		o := newSigningServer(t, key)
		requireUsed(t, postToken(t, o, signedForm(bearerForm(client), client)))
	})
	for name, grantType := range map[string]string{
		"client assertion wrong":                 grantJWTBearer,
		"client assertion wrong, a space before": " " + grantJWTBearer,
	} {
		t.Run(name, func(t *testing.T) {
			o := newSigningServer(t, key)
			form := signedForm(bearer, stranger.assertion(t, signingClientID, "client", nil))
			form.Set("grant_type", grantType)
			requireOAuthError(t, postToken(t, o, form), http.StatusUnauthorized, "invalid_client")
			requestTokens(t, o, signedForm(bearer, client))
		})
	}
	t.Run("client assertion used", func(t *testing.T) {
		o := newSigningServer(t, key)
		requestTokens(t, o, signedForm(newCodeForm(t, o, signingClientID), client))
		requireUsed(t, postToken(t, o, signedForm(bearer, client)))
		requestTokens(t, o, bearer)
	})
	t.Run("client assertion of an unknown type", func(t *testing.T) {
		o := newSigningServer(t, key)
		form := signedForm(bearer, client)
		form.Set("client_assertion_type", "x")
		requireOAuthError(t, postToken(t, o, form), http.StatusBadRequest, "invalid_request")
		requestTokens(t, o, bearer)
	})
	t.Run("bearer assertion wrong", func(t *testing.T) {
		o := newSigningServer(t, key)
		wrong := bearerForm(bearerAssertion(t, stranger, signingClientID, "bearer"))
		requireOAuthError(
			t, postToken(t, o, signedForm(wrong, client)), http.StatusBadRequest, "invalid_grant",
		)
		requestTokens(t, o, signedForm(newCodeForm(t, o, signingClientID), client))
	})
}

const signInAgain = "sign in again"

func TestSessionKeepsItsClientKey(t *testing.T) {
	first, second := newClientKey(t, "key-1"), newClientKey(t, "key-2")
	inline := func(keys ...clientKey) documents {
		return documents{signingClientID: signingDocument(signingClientID, keys...)}
	}
	atURI := func(keys ...clientKey) documents {
		doc := signingDocument(signingClientID)
		delete(doc, "jwks")
		doc["jwks_uri"] = signingKeysURI
		return documents{signingClientID: doc, signingKeysURI: keySet(keys...)}
	}
	unsigned := func() documents {
		doc := signingDocument(signingClientID)
		for _, name := range []string{"jwks", "token_endpoint_auth_signing_alg"} {
			delete(doc, name)
		}
		doc["token_endpoint_auth_method"] = "none"
		return documents{signingClientID: doc}
	}
	refresh := func(tokens issuedTokens) url.Values {
		return refreshForm(signingClientID, tokens.Refresh)
	}

	for name, keysAt := range map[string]func(...clientKey) documents{
		"keys in the document": inline, "keys at a URL": atURI,
	} {
		t.Run(name, func(t *testing.T) {
			o := newTestServer(t)
			publish(o, keysAt(first, second))
			code := newCodeForm(t, o, signingClientID)
			require.Empty(t, storedCode(t, o, code.Get("code")).ClientKey)
			tokens := requestTokens(t, o, first.signed(t, code))
			require.Equal(t, first.thumbprint(t), storedRefresh(t, o, tokens.Refresh).ClientKey)

			requireInvalidGrant(t, o, second.signed(t, refresh(tokens)), signInAgain)
			tokens = requestTokens(t, o, first.signed(t, refresh(tokens)))

			// Another key under the name of the first, then the first under
			// another name.
			publish(o, keysAt(second.as("key-1")))
			requireInvalidGrant(t, o, second.as("key-1").signed(t, refresh(tokens)), signInAgain)
			publish(o, keysAt(second, first.as("renamed")))
			tokens = requestTokens(t, o, first.as("renamed").signed(t, refresh(tokens)))

			// Without any key it can't be the same client either.
			publish(o, unsigned())
			requireInvalidGrant(t, o, refresh(tokens), signInAgain)
			publish(o, keysAt(first, second))
			tokens = requestTokens(t, o, first.signed(t, refresh(tokens)))
			require.Equal(t, first.thumbprint(t), storedRefresh(t, o, tokens.Refresh).ClientKey)
		})
	}

	t.Run("keys that move to a URL", func(t *testing.T) {
		o := newTestServer(t)
		publish(o, inline(first))
		tokens := requestTokens(t, o, first.signed(t, newCodeForm(t, o, signingClientID)))
		publish(o, atURI(second, first))
		requestTokens(t, o, first.signed(t, refresh(tokens)))
	})
	t.Run("a key added at the URL", func(t *testing.T) {
		o := newTestServer(t)
		docs := atURI(first)
		publish(o, docs)
		tokens := requestTokens(t, o, first.signed(t, newCodeForm(t, o, signingClientID)))
		docs[signingKeysURI] = keySet(first, second)
		requireInvalidGrant(t, o, second.signed(t, refresh(tokens)), signInAgain)
		again := requestTokens(t, o, second.signed(t, newCodeForm(t, o, signingClientID)))
		requestTokens(t, o, second.signed(t, refresh(again)))
		requestTokens(t, o, first.signed(t, refresh(tokens)))
	})
	t.Run("a session from before keys were recorded", func(t *testing.T) {
		o := newTestServer(t)
		publish(o, inline(first, second))
		tokens := requestTokens(t, o, first.signed(t, newCodeForm(t, o, signingClientID)))
		makeOld(t, o, signingClientID, tokens.Refresh)
		tokens = requestTokens(t, o, second.signed(t, refresh(tokens)))
		requireInvalidGrant(t, o, first.signed(t, refresh(tokens)), signInAgain)
		requestTokens(t, o, second.signed(t, refresh(tokens)))
	})
	t.Run("a client that starts to sign", func(t *testing.T) {
		o := newTestServer(t)
		publish(o, unsigned())
		tokens := requestTokens(t, o, newCodeForm(t, o, signingClientID))
		tokens = requestTokens(t, o, refresh(tokens))
		require.Empty(t, storedRefresh(t, o, tokens.Refresh).ClientKey)
		publish(o, inline(first, second))
		tokens = requestTokens(t, o, first.signed(t, refresh(tokens)))
		requireInvalidGrant(t, o, second.signed(t, refresh(tokens)), signInAgain)
	})
	t.Run("a code that names a key", func(t *testing.T) {
		o := newTestServer(t)
		publish(o, inline(first, second))
		form := newCodeForm(t, o, signingClientID)
		g := storedCode(t, o, form.Get("code"))
		g.ClientKey = first.thumbprint(t)
		require.NoError(t, o.storage.putGrant(t.Context(),
			codeKey(signatureOf(t, o, fosite.AuthorizeCode, form.Get("code"))), g))
		requireInvalidGrant(t, o, second.signed(t, form), signInAgain)
		requestTokens(t, o, first.signed(t, form))
	})
}

// keySets answers each question for a client's keys with the next of its sets,
// and records which asked for a new copy.
type keySets struct {
	sets  []*jose.JSONWebKeySet
	fresh []bool
}

func (s *keySets) Resolve(
	_ context.Context, _ string, ignoreCache bool,
) (*jose.JSONWebKeySet, error) {
	if len(s.fresh) == len(s.sets) {
		return nil, errors.New("asked too often")
	}
	s.fresh = append(s.fresh, ignoreCache)
	return s.sets[len(s.fresh)-1], nil
}

// A client may change its keys right after fosite accepted an assertion. The
// session then belongs to the key that signed, or there is none.
func TestClientKeyChangesMeanwhile(t *testing.T) {
	key, other := newClientKey(t, "key-1"), newClientKey(t, "key-1")
	newServer := func(sets ...*jose.JSONWebKeySet) (*OAuthServer, *keySets) {
		o := newTestServer(t)
		doc := signingDocument(signingClientID)
		delete(doc, "jwks")
		doc["jwks_uri"] = signingKeysURI
		publish(o, documents{signingClientID: doc})
		fetcher := &keySets{sets: sets}
		o.config.JWKSFetcherStrategy = fetcher
		return o, fetcher
	}

	t.Run("and back", func(t *testing.T) {
		o, fetcher := newServer(keySet(key), keySet(other), keySet(other, key))
		tokens := requestTokens(t, o, key.signed(t, newCodeForm(t, o, signingClientID)))
		require.Equal(t, key.thumbprint(t), storedRefresh(t, o, tokens.Refresh).ClientKey)
		require.Equal(t, []bool{false, false, true}, fetcher.fresh)
	})
	t.Run("for good", func(t *testing.T) {
		o, fetcher := newServer(keySet(key), keySet(other), keySet(other))
		form := newCodeForm(t, o, signingClientID)
		once := signedForm(form, key.assertion(t, signingClientID, "once", nil))
		requireOAuthError(t, postToken(t, o, once), http.StatusUnauthorized, "invalid_client")

		fetcher.sets, fetcher.fresh = []*jose.JSONWebKeySet{keySet(key), keySet(key)}, nil
		requestTokens(t, o, once)
	})
}

func TestAssertionsAreNotLoggedOrTraced(t *testing.T) {
	key, stranger := newClientKey(t, "key-1"), newClientKey(t, "key-2")
	o := newSigningServer(t, key)
	publish(o, documents{signingClientID: signingDocument(signingClientID, key, stranger)})
	client := key.assertion(t, signingClientID, "client-jti", nil)
	bearer := bearerAssertion(t, key, signingClientID, "bearer-jti")

	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	traced := tracedBy(t, func() {
		form := signedForm(newCodeForm(t, o, signingClientID), client)
		tokens := requestTokens(t, o, form)
		requireUsed(t, postToken(t, o, form))
		requireOAuthError(t, postPAR(t, o, signedForm(signingRequest(signingClientID), client)),
			http.StatusUnauthorized, "invalid_client")
		requireInvalidGrant(t, o,
			stranger.signed(t, refreshForm(signingClientID, tokens.Refresh)), signInAgain)
		requestTokens(t, o, bearerForm(bearer))
		requireUsed(t, postToken(t, o, bearerForm(bearer)))
		repair := claimsFail(o)
		requireOAuthError(t, postToken(t, o, bearerForm(
			bearerAssertion(t, key, signingClientID, "failed-jti"),
		)), http.StatusInternalServerError, "server_error")
		repair()
	})
	require.Contains(t, logs.String(), "10.0.0.1")
	for _, secret := range []string{
		client, bearer, "-jti", key.thumbprint(t), stranger.thumbprint(t),
	} {
		require.False(t, strings.Contains(logs.String()+traced, secret),
			fmt.Sprintf("%.40s is in a log or trace", secret))
	}
}

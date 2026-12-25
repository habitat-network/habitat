package oauthserver

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v3"
	"github.com/go-jose/go-jose/v3/jwt"
	"github.com/ory/fosite"

	"github.com/habitat-network/habitat/internal/keyval"
)

// grantJWTBearer is the grant type of a request with a service's own assertion.
const grantJWTBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer"

// authenticateClient is fosite's client authentication, which also notes the
// key that signed the client's assertion on the client it returns, and accepts
// each assertion once.
func (o *OAuthServer) authenticateClient(
	ctx context.Context, r *http.Request, form url.Values,
) (fosite.Client, error) {
	signs := form.Get("client_assertion_type") != ""
	if signs {
		if err := checkToken(form.Get("client_assertion"), fosite.ErrInvalidClient); err != nil {
			return nil, err
		}
	}
	f := &fosite.Fosite{Store: o.storage, Config: o.config}
	c, err := f.DefaultClientAuthenticationStrategy(ctx, r, form)
	if err != nil {
		return nil, err
	}
	if !signs {
		return c, nil
	}
	assertion, err := jwt.ParseSigned(form.Get("client_assertion"))
	if err != nil {
		return nil, fosite.ErrInvalidClient.WithWrap(err).WithDebug(err.Error())
	}
	claim, err := o.newClaim(ctx, assertion, fosite.ErrInvalidClient)
	if err != nil {
		return nil, err
	}
	signed := *c.(*client) // GetClient returns no other type
	if signed.key, err = o.signingKey(ctx, &signed, assertion); err != nil {
		return nil, err
	}
	if err := o.claimAssertion(ctx, claim); err != nil {
		return nil, err
	}
	return &signed, nil
}

// signingKey is the thumbprint of the key of c that signed assertion, which
// fosite has accepted. fosite doesn't say which key that was, so the signature is
// checked again: the key's name in the assertion proves nothing, and keys at a
// URL may have changed since. fosite's cache of those takes a moment to store
// them, so this may fetch them again right after fosite did.
func (o *OAuthServer) signingKey(
	ctx context.Context, c *client, assertion *jwt.JSONWebToken,
) (string, error) {
	if keys := c.GetJSONWebKeys(); keys != nil {
		return verifyingKey(keys, assertion)
	}
	fetcher := o.config.GetJWKSFetcherStrategy(ctx)
	keys, err := fetcher.Resolve(ctx, c.GetJSONWebKeysURI(), false)
	if err != nil {
		return "", err
	}
	if key, err := verifyingKey(keys, assertion); err == nil {
		return key, nil
	}
	if keys, err = fetcher.Resolve(ctx, c.GetJSONWebKeysURI(), true); err != nil {
		return "", err
	}
	return verifyingKey(keys, assertion)
}

// maxKeysTried bounds the signatures checked against one set of keys. Anyone can
// publish a client with thousands of them, also under one name.
const maxKeysTried = 3

// verifyingKey is the thumbprint of the one of keys that signed assertion.
func verifyingKey(keys *jose.JSONWebKeySet, assertion *jwt.JSONWebToken) (string, error) {
	tried := 0
	for _, key := range keys.Keys {
		if !maySign(key, assertion.Headers[0]) {
			continue
		}
		if tried == maxKeysTried {
			break
		}
		tried++
		if assertion.Claims(key) != nil {
			continue
		}
		sum, err := key.Thumbprint(crypto.SHA256)
		if err != nil {
			return "", fosite.ErrInvalidClient.WithWrap(err).WithDebug(err.Error())
		}
		return base64.RawURLEncoding.EncodeToString(sum), nil
	}
	return "", fosite.ErrInvalidClient.WithHint(
		"The client no longer publishes the key that signed the 'client_assertion'.",
	)
}

// maySign reports whether fosite would consider key for an assertion with
// header: it is for signing, of the right type, and has the name the header
// gives, if any.
func maySign(key jose.JSONWebKey, header jose.Header) bool {
	if key.Use != "sig" || header.KeyID != "" && key.KeyID != header.KeyID {
		return false
	}
	var ok bool
	if strings.HasPrefix(header.Algorithm, "ES") {
		_, ok = key.Key.(*ecdsa.PublicKey)
	} else {
		_, ok = key.Key.(*rsa.PublicKey)
	}
	return ok
}

// errNotClaimed means that the store couldn't record that an assertion was used.
var errNotClaimed = errors.New("assertion not claimed")

// claimSlack is how far apart clocks may be. An assertion may expire this much
// later than the longest one does, since its client's clock may be ahead. A used
// one is remembered this much longer than it lasts, since another server's clock
// may be behind.
const claimSlack = time.Minute

// assertionClaim is what the store needs to know of an assertion to use it up.
type assertionClaim struct {
	key   string
	lasts time.Duration
}

// newClaim reads what claims assertion, which fosite must have accepted. One
// that expires too far from now is refused with refusal: anyone can publish a
// client, and used assertions are stored until they expire. fosite has the same
// limit for a service's own, but counts from when it says it was issued.
func (o *OAuthServer) newClaim(
	ctx context.Context, assertion *jwt.JSONWebToken, refusal *fosite.RFC6749Error,
) (assertionClaim, error) {
	var claims struct {
		Issuer string  `json:"iss"`
		ID     string  `json:"jti"`
		Expiry float64 `json:"exp"`
	}
	if err := assertion.UnsafeClaimsWithoutVerification(&claims); err != nil {
		return assertionClaim{}, refusal.WithWrap(err).WithDebug(err.Error())
	}
	left := claims.Expiry - float64(time.Now().Unix())
	longest := o.config.GetJWTMaxDuration(ctx)
	// fosite takes an exp of 0 for an assertion that never expires.
	if left > (longest+claimSlack).Seconds() || math.Trunc(claims.Expiry) == 0 {
		return assertionClaim{}, refusal.WithHintf("An assertion must expire within %s.", longest)
	}
	return assertionClaim{
		key:   assertionKey(claims.Issuer, claims.ID),
		lasts: time.Duration(max(left, 0))*time.Second + claimSlack,
	}, nil
}

// claimAssertion uses an assertion up. Everything about it must have been
// verified before, or a forged one could use up the name of a good one.
func (o *OAuthServer) claimAssertion(ctx context.Context, claim assertionClaim) error {
	err := o.storage.kv.PutIfAbsent(ctx, claim.key, o.storage.now(), claim.lasts)
	if errors.Is(err, keyval.ErrAlreadyExists) {
		return fosite.ErrJTIKnown.WithHint("Each request needs a new assertion.")
	}
	if err != nil {
		return notClaimed(fmt.Errorf("%w: %w", errNotClaimed, err))
	}
	return nil
}

// notClaimed is the answer to a request whose assertion failed with
// errNotClaimed.
func notClaimed(err error) error {
	return fosite.ErrServerError.WithWrap(err).WithDebug(err.Error())
}

// isJWTBearer reports whether fosite takes form for a JWT bearer request.
func isJWTBearer(form url.Values) bool {
	types := fosite.RemoveEmpty(strings.Split(form.Get("grant_type"), " "))
	return fosite.Arguments(types).ExactOne(grantJWTBearer)
}

// takeClientAssertion takes the client assertion out of a JWT bearer request,
// and returns the form it came in, or nil if there was none. This grant needs
// none, so fosite would go on with the request when it is wrong, and use it up
// when the bearer assertion is wrong. claimBearer checks it instead.
func takeClientAssertion(r *http.Request) (url.Values, error) {
	// As fosite does it, which wouldn't see an error a second time.
	err := r.ParseMultipartForm(1 << 20)
	if err != nil && !errors.Is(err, http.ErrNotMultipart) {
		return nil, fosite.ErrInvalidRequest.WithWrap(err).WithDebug(err.Error()).WithHint(
			"Unable to parse HTTP body, make sure to send a properly formatted form request body.",
		)
	}
	if !isJWTBearer(r.PostForm) ||
		!r.PostForm.Has("client_assertion") && !r.PostForm.Has("client_assertion_type") {
		return nil, nil
	}
	taken := maps.Clone(r.PostForm)
	r.PostForm.Del("client_assertion")
	r.PostForm.Del("client_assertion_type")
	return taken, nil
}

// claimBearer uses up the assertion of a JWT bearer request that fosite has
// accepted. The client assertion that takeClientAssertion returned goes first:
// if it is refused, the request can be sent again with another.
func (o *OAuthServer) claimBearer(
	ctx context.Context, r *http.Request, req fosite.AccessRequester, taken url.Values,
) error {
	assertion, err := jwt.ParseSigned(req.GetRequestForm().Get("assertion"))
	if err != nil {
		return fosite.ErrInvalidGrant.WithWrap(err).WithDebug(err.Error())
	}
	claim, err := o.newClaim(ctx, assertion, fosite.ErrInvalidGrant)
	if err != nil {
		return err
	}
	if taken != nil {
		if _, err := o.authenticateClient(ctx, r, taken); err != nil {
			return err
		}
	}
	return o.claimAssertion(ctx, claim)
}

// checkClientKey refuses a token request whose client signed in with another
// key than the one it has now, or has none now. A session without a key takes
// this one, if there is any: it is new, from before keys were stored, or its
// client didn't sign.
func checkClientKey(req fosite.AccessRequester) error {
	key := req.GetClient().(*client).key // GetClient returns no other type
	sess := sessionOf(req)
	if sess.ClientKey == "" {
		sess.ClientKey = key
	}
	if sess.ClientKey == key {
		return nil
	}
	return fosite.ErrInvalidGrant.WithHint(
		"The client signed in with another key than it uses now, and must sign in again.",
	)
}

package oauthserver

import (
	"context"
	"crypto"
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
	f := &fosite.Fosite{Store: o.storage, Config: o.config}
	c, err := f.DefaultClientAuthenticationStrategy(ctx, r, form)
	if err != nil {
		return nil, err
	}
	if form.Get("client_assertion_type") == "" {
		return c, nil
	}
	assertion, err := jwt.ParseSigned(form.Get("client_assertion"))
	if err != nil {
		return nil, fosite.ErrInvalidClient.WithWrap(err).WithDebug(err.Error())
	}
	signed := *c.(*client) // GetClient returns no other type
	if signed.key, err = o.signingKey(ctx, &signed, assertion); err != nil {
		return nil, err
	}
	if err := o.claimAssertion(ctx, assertion); err != nil {
		return nil, err
	}
	return &signed, nil
}

// signingKey is the thumbprint of the key of c that signed assertion, which
// fosite has accepted. fosite doesn't say which key that was, so the signature is
// checked again: the key's name in the assertion proves nothing, and keys at a
// URL may have changed since.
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

// verifyingKey is the thumbprint of the one of keys that signed assertion.
func verifyingKey(keys *jose.JSONWebKeySet, assertion *jwt.JSONWebToken) (string, error) {
	for _, key := range keys.Keys {
		if assertion.Claims(key) != nil {
			continue
		}
		sum, err := key.Thumbprint(crypto.SHA256)
		if err != nil {
			continue
		}
		return base64.RawURLEncoding.EncodeToString(sum), nil
	}
	return "", fosite.ErrInvalidClient.WithHint(
		"The client no longer publishes the key that signed the 'client_assertion'.",
	)
}

// errNotClaimed means that the store couldn't record that an assertion was used.
var errNotClaimed = errors.New("assertion not claimed")

// claimAssertion uses assertion up. Everything about it must have been verified
// before, or a forged one could use up the name of a good one.
func (o *OAuthServer) claimAssertion(ctx context.Context, assertion *jwt.JSONWebToken) error {
	var claims struct {
		Issuer string  `json:"iss"`
		ID     string  `json:"jti"`
		Expiry float64 `json:"exp"`
	}
	if err := assertion.UnsafeClaimsWithoutVerification(&claims); err != nil {
		return fosite.ErrInvalidRequest.WithWrap(err).WithDebug(err.Error())
	}
	err := o.storage.kv.PutIfAbsent(
		ctx, assertionKey(claims.Issuer, claims.ID), o.storage.now(), claimLifetime(claims.Expiry),
	)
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

const (
	// claimSlack is how much longer a used assertion is remembered than it lasts,
	// since another server's clock may be a little behind.
	claimSlack = time.Minute
	// longestClaim stands for ever. Much more doesn't fit in a time.Duration.
	longestClaim = 100 * 365 * 24 * time.Hour
)

// claimLifetime is how long to remember a used assertion that expires at exp, in
// seconds since 1970. fosite takes an exp of 0 for one that never does.
func claimLifetime(exp float64) time.Duration {
	left := exp - float64(time.Now().Unix())
	if math.Trunc(exp) == 0 {
		left = longestClaim.Seconds()
	}
	left = min(max(left, 0), longestClaim.Seconds())
	return time.Duration(left)*time.Second + claimSlack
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
func takeClientAssertion(r *http.Request) url.Values {
	_ = r.ParseMultipartForm(1 << 20) // fosite does the same, and answers a failure
	if !isJWTBearer(r.PostForm) ||
		!r.PostForm.Has("client_assertion") && !r.PostForm.Has("client_assertion_type") {
		return nil
	}
	taken := maps.Clone(r.PostForm)
	r.PostForm.Del("client_assertion")
	r.PostForm.Del("client_assertion_type")
	return taken
}

// claimBearer uses up the assertion of a JWT bearer request that fosite has
// accepted. The client assertion that takeClientAssertion returned goes first:
// if it is refused, the request can be sent again with another.
func (o *OAuthServer) claimBearer(
	ctx context.Context, r *http.Request, req fosite.AccessRequester, taken url.Values,
) error {
	if taken != nil {
		if _, err := o.authenticateClient(ctx, r, taken); err != nil {
			return err
		}
	}
	assertion, err := jwt.ParseSigned(req.GetRequestForm().Get("assertion"))
	if err != nil {
		return fosite.ErrInvalidGrant.WithWrap(err).WithDebug(err.Error())
	}
	return o.claimAssertion(ctx, assertion)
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

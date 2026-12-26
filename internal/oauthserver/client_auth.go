package oauthserver

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-jose/go-jose/v3"
	josev4 "github.com/go-jose/go-jose/v4"
	"github.com/ory/fosite"

	"github.com/habitat-network/habitat/internal/signedtoken"
)

const (
	// grantJWTBearer is the grant type of a request with a service's own assertion.
	grantJWTBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	// assertionJWTBearer is the only client_assertion_type fosite takes.
	assertionJWTBearer = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
)

// authenticateClient is fosite's client authentication, which parses a client
// assertion only if it passes checkToken. It also notes the key that signed the
// assertion on the client it returns.
func (o *OAuthServer) authenticateClient(
	ctx context.Context, r *http.Request, form url.Values,
) (fosite.Client, error) {
	signs := form.Get("client_assertion_type") == assertionJWTBearer
	if signs {
		if err := checkToken(form.Get("client_assertion"), fosite.ErrInvalidClient); err != nil {
			return nil, err
		}
	}
	f := &fosite.Fosite{Store: o.storage, Config: o.config}
	c, err := f.DefaultClientAuthenticationStrategy(ctx, r, form)
	if err != nil || !signs {
		return c, err
	}
	signed := *c.(*client) // GetClient returns no other type
	if signed.key, err = o.signingKey(ctx, &signed, form.Get("client_assertion")); err != nil {
		return nil, err
	}
	return &signed, nil
}

// signingKey is the thumbprint of the key of c that fosite checked assertion
// with. fosite doesn't say which one that was, so this finds it as fosite does.
func (o *OAuthServer) signingKey(
	ctx context.Context, c *client, assertion string,
) (string, error) {
	token, err := signedtoken.Parse(assertion)
	if err != nil {
		return "", fosite.ErrInvalidClient.WithWrap(err).WithDebug(err.Error())
	}
	if keys := c.GetJSONWebKeys(); keys != nil {
		return findKey(keys, token.Headers[0])
	}
	fetcher := o.config.GetJWKSFetcherStrategy(ctx)
	keys, err := fetcher.Resolve(ctx, c.GetJSONWebKeysURI(), false)
	if err != nil {
		return "", err
	}
	if key, err := findKey(keys, token.Headers[0]); err == nil {
		return key, nil
	}
	if keys, err = fetcher.Resolve(ctx, c.GetJSONWebKeysURI(), true); err != nil {
		return "", err
	}
	return findKey(keys, token.Headers[0])
}

// findKey is the thumbprint of the key fosite picks from keys for a token with
// header: the first for signing with the token's kid, if it has one, and of the
// type its algorithm needs.
func findKey(keys *jose.JSONWebKeySet, header josev4.Header) (string, error) {
	for _, key := range keys.Keys {
		if key.Use != "sig" || header.KeyID != "" && key.KeyID != header.KeyID {
			continue
		}
		var ok bool
		if strings.HasPrefix(header.Algorithm, "ES") {
			_, ok = key.Key.(*ecdsa.PublicKey)
		} else {
			_, ok = key.Key.(*rsa.PublicKey)
		}
		if !ok {
			continue
		}
		sum, err := key.Thumbprint(crypto.SHA256)
		return base64.RawURLEncoding.EncodeToString(sum), err
	}
	return "", fosite.ErrInvalidClient.WithHint(
		"The client no longer publishes the key that signed the 'client_assertion'.",
	)
}

// isJWTBearer reports whether fosite takes form for a JWT bearer request.
func isJWTBearer(form url.Values) bool {
	types := fosite.RemoveEmpty(strings.Split(form.Get("grant_type"), " "))
	return fosite.Arguments(types).ExactOne(grantJWTBearer)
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

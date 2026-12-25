package oauthserver

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/ory/fosite"
)

const (
	// grantJWTBearer is the grant type of a request with a service's own assertion.
	grantJWTBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	// assertionJWTBearer is the only client_assertion_type fosite takes.
	assertionJWTBearer = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
)

// authenticateClient is fosite's client authentication, which parses a client
// assertion only if it passes checkToken.
func (o *OAuthServer) authenticateClient(
	ctx context.Context, r *http.Request, form url.Values,
) (fosite.Client, error) {
	if form.Get("client_assertion_type") == assertionJWTBearer {
		if err := checkToken(form.Get("client_assertion"), fosite.ErrInvalidClient); err != nil {
			return nil, err
		}
	}
	f := &fosite.Fosite{Store: o.storage, Config: o.config}
	return f.DefaultClientAuthenticationStrategy(ctx, r, form)
}

// isJWTBearer reports whether fosite takes form for a JWT bearer request.
func isJWTBearer(form url.Values) bool {
	types := fosite.RemoveEmpty(strings.Split(form.Get("grant_type"), " "))
	return fosite.Arguments(types).ExactOne(grantJWTBearer)
}

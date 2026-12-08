package testutil

import (
	"net/http"

	"github.com/habitat-network/habitat/internal/authn"
)

// Verifier implements [authn.Verifier] for tests: it handles every request
// and authenticates it as Caller, or fails with Err when that is set. A test
// may change either between requests.
type Verifier struct {
	Caller authn.Caller
	Err    error
}

var _ authn.Verifier = (*Verifier)(nil)

// CanHandle implements [authn.Verifier].
func (v *Verifier) CanHandle(*http.Request) bool { return true }

// Authenticate implements [authn.Verifier].
func (v *Verifier) Authenticate(*http.Request) (authn.Caller, error) {
	if v.Err != nil {
		return nil, v.Err
	}
	return v.Caller, nil
}

// AuthenticatesAs returns an [authn.Authenticator] that authenticates every
// OAuth request as caller, for handlers that only ask who is calling. The
// caller is checked against no access rules, so it is denied every question.
func AuthenticatesAs(caller authn.Caller) *authn.Authenticator {
	return authn.NewAuthenticator(nil, &Verifier{Caller: caller}, nil, nil)
}

// Refuses returns an [authn.Authenticator] that refuses every OAuth request
// as carrying an invalid access token.
func Refuses() *authn.Authenticator {
	return authn.NewAuthenticator(nil, &Verifier{Err: authn.ErrInvalidToken}, nil, nil)
}

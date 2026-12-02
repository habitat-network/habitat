package authn

import (
	"errors"
	"fmt"
	"net/http"

	"go.opentelemetry.io/otel/trace"

	"github.com/habitat-network/habitat/internal/telemetry"
)

var (
	// ErrNoCredential means the request carries no credential that one of the
	// accepted methods handles: none at all, or one of a kind the endpoint
	// does not take. The request is unauthenticated (HTTP 401).
	ErrNoCredential = errors.New("no credential for an accepted auth method")
	// ErrInvalidCredential means the request's credential failed
	// verification: malformed, badly signed, expired, revoked or addressed
	// elsewhere. The request is unauthenticated (HTTP 401).
	ErrInvalidCredential = errors.New("invalid credential")
	// ErrCredentialRevoked is the [ErrInvalidCredential] of a space
	// credential its authority revoked, which clients are told by name.
	ErrCredentialRevoked = errors.New("space credential was revoked")
	// ErrInvalidToken is the [ErrInvalidCredential] of an OAuth access token:
	// expired, revoked or otherwise not valid. Clients are told with RFC
	// 6750's error="invalid_token", which is what makes them refresh it.
	ErrInvalidToken = fmt.Errorf("%w: invalid access token", ErrInvalidCredential)
	// ErrMalformedCredential is the [ErrInvalidCredential] of a credential
	// that does not parse, verify or bind to its request, which clients are
	// told as an invalid request (HTTP 400), as space credentials always
	// have been.
	ErrMalformedCredential = fmt.Errorf("%w: malformed", ErrInvalidCredential)
)

// Verifier verifies one kind of credential without answering the request.
// The OAuth server, [AtprotoServiceAuthMethod] and [SpaceCredentialAuthMethod]
// implement it.
type Verifier interface {
	// CanHandle reports whether r presents this kind of credential.
	CanHandle(r *http.Request) bool
	// Authenticate verifies r's credential and returns who it identifies, as
	// a struct literal of one of the [Caller] types: the [Authenticator]
	// gives it the rules it answers against. A credential that fails
	// verification returns an error wrapping [ErrInvalidCredential]; any
	// other error is a failure to check it.
	Authenticate(r *http.Request) (Caller, error)
}

// Authenticator establishes who is calling. It decides nothing about what
// the caller may do, which the [Caller] it returns answers, and never
// answers the request.
type Authenticator struct {
	access          *Access
	oauth           Verifier
	serviceAuth     Verifier
	spaceCredential Verifier
}

// NewAuthenticator authenticates requests with the given verifier for each
// method, and has the callers it returns answer against access. A nil
// verifier means the method is not offered.
func NewAuthenticator(
	access *Access,
	oauth, serviceAuth, spaceCredential Verifier,
) *Authenticator {
	return &Authenticator{
		access:          access,
		oauth:           oauth,
		serviceAuth:     serviceAuth,
		spaceCredential: spaceCredential,
	}
}

func (a *Authenticator) verifier(method ValidatorMethod) Verifier {
	switch method {
	case ValidatorMethodOAuth:
		return a.oauth
	case ValidatorMethodServiceAuth:
		return a.serviceAuth
	case ValidatorMethodSpaceCredential:
		return a.spaceCredential
	case ValidatorMethodNone:
	}
	return nil
}

// Authenticate verifies r's credential with the first of the accepted
// methods that handles it, and returns who is calling. It writes no response.
//
// It returns [ErrNoCredential] when no accepted method handles the request,
// and an error wrapping [ErrInvalidCredential] when the credential fails
// verification. Any other error is a failure to check the credential.
func (a *Authenticator) Authenticate(r *http.Request, accept ...ValidatorMethod) (Caller, error) {
	for _, method := range accept {
		verifier := a.verifier(method)
		if verifier == nil || !verifier.CanHandle(r) {
			continue
		}
		caller, err := verifier.Authenticate(r)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		span := trace.SpanFromContext(r.Context())
		span.SetAttributes(telemetry.AuthMethodKey.String(method.String()))
		span.SetAttributes(caller.spanAttributes()...)
		return caller.bind(a.access), nil
	}
	return nil, ErrNoCredential
}

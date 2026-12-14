package pearserver

import (
	"errors"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/authn/authnhttp"
	"github.com/habitat-network/habitat/internal/httpx"
)

// fail answers a request that could not be authenticated or was not allowed
// what it asked, with err from [authn.Authenticator.Authenticate] or from one
// of the [authn.Caller] questions. It is the one place such an error becomes
// a status and an XRPC error name:
//
//	credential missing or refused               as [authnhttp.WriteError] answers
//	space missing, deleted or hosted elsewhere  400 SpaceNotFound
//	space credential for another space          401 Unauthorized
//	denied                                      400 SpaceNotFound
//	anything else                               500 ServerError
//
// In particular a caller the space does not admit is told the space is not there, and a
// lookup that failed is a server error, never a denial.
func (p *PearServer) fail(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	switch {
	case errors.Is(err, authn.ErrNoCredential),
		errors.Is(err, authn.ErrInvalidCredential),
		errors.Is(err, authn.ErrCredentialRevoked):
		authnhttp.WriteError(w, r, err)
	case errors.Is(err, authn.ErrSpaceNotFound):
		httpx.WriteSpaceNotFound(ctx, w, err)
	case errors.Is(err, authn.ErrCredentialMismatch):
		httpx.WriteUnauthorized(ctx, w, "space credential mismatch", nil)
	case errors.Is(err, authn.ErrDenied):
		httpx.WriteSpaceNotFound(ctx, w, err)
	default:
		httpx.WriteServerError(ctx, w, err)
	}
}

// callerAccount authenticates a request with one of methods for a handler
// that only needs to know which account is calling: the method acts on that
// account alone, so there is nothing further to ask the caller. It answers
// failures on w.
func (p *PearServer) callerAccount(
	w http.ResponseWriter, r *http.Request, methods ...authn.ValidatorMethod,
) (syntax.DID, bool) {
	caller, err := p.authn.Authenticate(r, methods...)
	if err != nil {
		p.fail(w, r, err)
		return "", false
	}
	did, ok := caller.Subject()
	if !ok {
		p.fail(w, r, authn.ErrNoCredential)
		return "", false
	}
	return did, true
}

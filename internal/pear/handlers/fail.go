package handlers

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/authn/authnhttp"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// Fail answers a request that could not be authenticated or was not allowed
// what it asked, with err from [authn.Authenticator.Authenticate] or from one
// of the [authn.Caller] questions. It is the one place such an error becomes
// a status and an XRPC error name:
//
//	credential missing or refused               as [authnhttp.WriteError] answers
//	space missing, deleted or hosted elsewhere  400 SpaceNotFound
//	space credential for another space          401 Unauthorized
//	group session or installed app refused
//	in its group's space                        403 NotAuthorized
//	denied                                      400 SpaceNotFound
//	anything else                               500 ServerError
//
// In particular a caller the space does not admit is told the space is not
// there, and a lookup that failed is a server error, never a denial.
//
// A group session or installed app refused in its own group's space is told
// that instead, because it takes SpaceNotFound to mean the space was deleted
// and what it held is gone. The answer is the same for a space that never
// existed, so it gives nothing away.
func Fail(w http.ResponseWriter, r *http.Request, err error) {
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
	case errors.Is(err, authn.ErrSessionRefused):
		slog.WarnContext(ctx, "group session or installed app refused", "err", err)
		// Not err's own text, which can depend on whether the space exists.
		httpx.WriteError(
			ctx, w, "NotAuthorized", authn.ErrSessionRefused.Error(), http.StatusForbidden,
		)
	case errors.Is(err, authn.ErrDenied):
		httpx.WriteSpaceNotFound(ctx, w, err)
	default:
		httpx.WriteServerError(ctx, w, err)
	}
}

// IsInstalled reports whether caller is an app acting on its own for a group,
// rather than through someone's session.
func IsInstalled(caller authn.Caller) bool {
	_, isGroup := caller.AsGroupActor()
	_, isSession := caller.AsGroupSession()
	return isGroup && !isSession
}

// CallerAccount authenticates a request with one of methods for a handler
// that only needs to know which account is calling: the method acts on that
// account alone, so there is nothing further to ask the caller. It answers
// failures on w.
func CallerAccount(
	s *services.Services,
	w http.ResponseWriter, r *http.Request, methods ...authn.ValidatorMethod,
) (syntax.DID, bool) {
	caller, err := s.Authenticator.Authenticate(r, methods...)
	if err != nil {
		Fail(w, r, err)
		return "", false
	}
	did, ok := caller.Subject()
	if !ok {
		Fail(w, r, authn.ErrNoCredential)
		return "", false
	}
	return did, true
}

// AccountMethods are how an account calls a method that acts as it: its own
// OAuth session, or service auth its PDS proxied.
var AccountMethods = []authn.ValidatorMethod{
	authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth,
}

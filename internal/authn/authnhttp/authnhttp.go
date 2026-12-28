// Package authnhttp answers requests that failed authentication, so every
// handler that authenticates with an [authn.Authenticator] refuses a
// credential the same way.
package authnhttp

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
)

// WriteError answers a request with the error [authn.Authenticator.Authenticate]
// returned for it:
//
//	no credential an accepted method handles    401 Unauthorized
//	revoked space credential                    401 CredentialRevoked
//	invalid OAuth access token                  401 with WWW-Authenticate
//	service auth refused under its own name     401 under that name
//	malformed credential                        400 InvalidRequest
//	any other invalid credential                401 Unauthorized
//	anything else                               500 ServerError
//
// A credential that could not be checked is a server error, never a refusal.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	switch {
	case errors.Is(err, authn.ErrNoCredential):
		httpx.WriteUnauthorized(ctx, w, "no supported auth method", nil)
	case errors.Is(err, authn.ErrCredentialRevoked):
		httpx.WriteError(ctx, w, "CredentialRevoked", authn.Reason(err), http.StatusUnauthorized)
	case errors.Is(err, authn.ErrInvalidToken):
		slog.WarnContext(ctx, "invalid token", "err", err)
		// indigo's oauth.ClientSession refreshes its token and retries only
		// when a 401 carries exactly this header.
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		httpx.WriteError(ctx, w, "Unauthorized", "", http.StatusUnauthorized)
	case authn.ErrorName(err) != "":
		// Service auth names its refusals as the reference group host
		// does, with no WWW-Authenticate.
		httpx.WriteError(ctx, w, authn.ErrorName(err), authn.Reason(err), http.StatusUnauthorized)
	case errors.Is(err, authn.ErrMalformedCredential):
		httpx.WriteInvalidRequest(ctx, w, authn.Reason(err), err)
	case errors.Is(err, authn.ErrInvalidCredential):
		httpx.WriteUnauthorized(ctx, w, authn.Reason(err), err)
	default:
		httpx.WriteServerError(ctx, w, err)
	}
}

// WriteMintError answers a request with the error
// [authn.Caller.MintServiceAuth] returned for it: as [WriteScopeMissing] does
// when the token lacks the scope, 403 Forbidden, with the reason, when the
// caller may not have service auth signed for any other reason, and a server
// error when that could not be decided.
func WriteMintError(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	switch {
	case errors.Is(err, authn.ErrScopeMissing):
		WriteScopeMissing(w, r, err)
	case errors.Is(err, authn.ErrDenied):
		httpx.WriteError(ctx, w, "Forbidden", err.Error(), http.StatusForbidden)
	default:
		httpx.WriteServerError(ctx, w, err)
	}
}

// WriteScopeMissing answers a request with err, an [authn.ErrScopeMissing]:
// 403 ScopeMissingError, as the reference PDS answers a session that was not
// granted the scope for what it asked.
func WriteScopeMissing(w http.ResponseWriter, r *http.Request, err error) {
	httpx.WriteError(
		r.Context(), w, "ScopeMissingError", err.Error(), http.StatusForbidden,
	)
}

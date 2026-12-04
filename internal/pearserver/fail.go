package pearserver

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
)

// fail answers a request that could not be authenticated or was not allowed
// what it asked, with err from [authn.Authenticator.Authenticate] or from one
// of the [authn.Caller] questions. It is the one place such an error becomes
// a status and an XRPC error name:
//
//	no credential an accepted method handles    401 Unauthorized
//	revoked space credential                    401 CredentialRevoked
//	invalid OAuth token                         401 Unauthorized, WWW-Authenticate
//	credential that does not parse or verify    400 InvalidRequest
//	refused service auth token                  401 its own name (BadJwt...)
//	any other rejected credential               401 Unauthorized
//	space missing, deleted or hosted elsewhere  400 SpaceNotFound
//	space credential for another space          401 Unauthorized
//	denied                                      400 SpaceNotFound
//	anything else                               500 ServerError
//
// These are the answers the validator has always given. In particular a
// caller the space does not admit is told the space is not there, and a
// lookup that failed is a server error, never a denial.
func (p *PearServer) fail(w http.ResponseWriter, r *http.Request, err error) {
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

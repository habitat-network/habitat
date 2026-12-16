package space

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// NotifyCredentialRevoked implements com.atproto.space.notifyCredentialsRevoked
// on the repo host: the space's authority reports outstanding credentials,
// identified by jti, as revoked. Authenticated with service auth from the space
// authority, so only the space's owner can revoke its credentials.
//
// Each jti is remembered for an hour, the longest a credential can live, and
// a credential presenting one is refused. Revoking is idempotent, so
// an authority may safely retry.
func NotifyCredentialRevoked(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpaceNotifyCredentialsRevokedInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	did, ok := handlers.CallerAccount(s, w, r, authn.ValidatorMethodServiceAuth)
	if !ok {
		return
	}
	if did != spaceURI.SpaceAuthority() {
		httpx.WriteUnauthorized(ctx, w, "only the space authority can revoke credentials", nil)
		return
	}
	if len(input.Credentials) == 0 {
		httpx.WriteInvalidRequest(ctx, w, "jtis is required", nil)
		return
	}
	if err := s.CredentialRevocations.Revoke(ctx, spaceURI, input.Credentials); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("revoke credentials: %w", err))
		return
	}
}

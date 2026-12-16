package session

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/identity"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// GetSession implements com.atproto.server.getSession. For identities hosted
// on this instance (hive-managed) it responds with the caller's DID and handle
// resolved locally; for remote identities it forwards the request to their
// real PDS.
func GetSession(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	did, ok := handlers.CallerAccount(s, w, r, authn.ValidatorMethodOAuth)
	if !ok {
		return
	}
	ident, err := s.Hive.LookupDID(ctx, did)
	if errors.Is(err, identity.ErrDIDNotFound) {
		s.PDSForwarding.ServeHTTP(w, r)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("resolving identity: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, atproto.ServerGetSession_Output{
		Did:    ident.DID.String(),
		Handle: ident.Handle.String(),
	})

}

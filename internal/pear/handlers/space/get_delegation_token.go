package space

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/identity"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/utils"
)

func GetDelegationToken(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	space, ok := httpx.ParseSpaceURIInput(ctx, w, r.URL.Query().Get("space"), "space")
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if err := caller.DelegateRead(ctx, space); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	subject, ok := caller.Subject()
	if !ok {
		handlers.Fail(w, r, authn.ErrNoCredential)
		return
	}
	kid := "#atproto"
	privKey, err := s.Hive.PrivateKeyForDID(ctx, subject)
	if errors.Is(err, identity.ErrDIDNotFound) {
		privKey = s.HostKey
		kid = "#habitat"
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get private key: %w", err))
		return
	}
	token, err := utils.DelegationToken(privKey, subject, kid, space)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("sign token: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpaceGetDelegationTokenOutput{
		Token: token,
	})
}

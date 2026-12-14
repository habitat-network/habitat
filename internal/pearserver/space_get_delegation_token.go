package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/identity"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/utils"
)

func (p *PearServer) GetDelegationToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	space, ok := httpx.ParseSpaceURIInput(ctx, w, r.URL.Query().Get("space"), "space")
	if !ok {
		return
	}
	caller, err := p.authn.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	if err := caller.DelegateRead(ctx, space); err != nil {
		p.fail(w, r, err)
		return
	}
	subject, ok := caller.Subject()
	if !ok {
		p.fail(w, r, authn.ErrNoCredential)
		return
	}
	kid := "#atproto"
	privKey, err := p.hive.PrivateKeyForDID(ctx, subject)
	if errors.Is(err, identity.ErrDIDNotFound) {
		privKey = p.hostKey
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

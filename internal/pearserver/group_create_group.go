package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/identity"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
)

// CreateGroup implements network.habitat.group.createGroup: it creates an
// Atmosphere Groups group with the caller as its admin. It stands in for the
// group OAuth flow's prompt=create until that lands, and replaces
// network.habitat.opensocial.createOrg for org.atgrp groups.
func (p *PearServer) CreateGroup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth),
	).Validate(w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatGroupCreateGroupInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	if !parseHandle(ctx, w, input.Handle) {
		return
	}
	group, err := p.provisioner.CreateGroup(ctx, atgrp.CreateGroupInput{
		Handle:  input.Handle,
		Creator: credInfo.Subject,
		About: atgrp_api.OrgAtgrpAbout{
			DisplayName: input.DisplayName,
			Description: input.Description,
		},
	})
	switch {
	case errors.Is(err, hive.ErrNotCreated):
		writeHandleTaken(ctx, w)
	case errors.Is(err, identity.ErrInvalidHandle), errors.Is(err, atgrp.ErrInvalidRecord):
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("create group: %w", err))
	default:
		httpx.WriteJSON(
			ctx,
			w,
			http.StatusOK,
			habitat.NetworkHabitatGroupCreateGroupOutput{Group: group.String()},
		)
	}
}

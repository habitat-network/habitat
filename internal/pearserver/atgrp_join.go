package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/spaces"
)

// AtgrpRequestJoin implements org.atgrp.requestJoin: it admits the caller to a
// group that invited them. Habitat groups admit by invitation only, so a
// request without an invite is refused as JoinClosed.
func (p *PearServer) AtgrpRequestJoin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodServiceAuth),
	).Validate(w, r)
	if !ok {
		return
	}
	var input atgrp_api.RequestJoin_Input
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	group, ok := httpx.ParseDIDInput(ctx, w, input.Group, "group")
	if !ok {
		return
	}
	ref, err := p.groups.Join(ctx, group, credInfo.Subject, opt.Val(input.Invite))
	switch {
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteError(ctx, w, "GroupNotFound", "", http.StatusNotFound)
	case errors.Is(err, atgrp.ErrInvalidInvite):
		httpx.WriteError(ctx, w, "InvalidInvite", "", http.StatusBadRequest)
	case errors.Is(err, atgrp.ErrJoinClosed):
		httpx.WriteError(ctx, w, "JoinClosed", err.Error(), http.StatusForbidden)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("request join: %w", err))
	default:
		httpx.WriteJSON(ctx, w, atgrp_api.RequestJoin_Output{
			Status: "admitted", Membership: &ref,
		})
	}
}

// AtgrpLeaveGroup implements org.atgrp.leaveGroup.
func (p *PearServer) AtgrpLeaveGroup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodServiceAuth),
	).Validate(w, r)
	if !ok {
		return
	}
	var input atgrp_api.LeaveGroup_Input
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	group, ok := httpx.ParseDIDInput(ctx, w, input.Group, "group")
	if !ok {
		return
	}
	err := p.groups.Leave(ctx, group, credInfo.Subject)
	switch {
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteError(ctx, w, "GroupNotFound", "", http.StatusNotFound)
	case errors.Is(err, atgrp.ErrLastAdmin):
		httpx.WriteInvalidRequest(ctx, w, "the last administrator cannot leave", err)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("leave group: %w", err))
	}
}

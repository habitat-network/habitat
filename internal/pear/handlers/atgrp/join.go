package atgrp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spaces"
)

// RequestJoin implements org.atgrp.requestJoin: it admits the caller to a
// group that invited them. Habitat groups admit by invitation only, so a
// request without an invite is refused as JoinClosed.
func RequestJoin(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	did, ok := handlers.CallerAccount(s, w, r, authn.ValidatorMethodServiceAuth)
	if !ok {
		return
	}
	var input atgrp_api.OrgAtgrpRequestJoinInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	group, ok := httpx.ParseDIDInput(ctx, w, input.Group, "group")
	if !ok {
		return
	}
	ref, err := s.Groups.Join(ctx, group, did, input.Invite)
	switch {
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteError(ctx, w, "GroupNotFound", "", http.StatusBadRequest)
	case errors.Is(err, atgrp.ErrInvalidInvite):
		httpx.WriteError(ctx, w, "InvalidInvite", "", http.StatusBadRequest)
	case errors.Is(err, atgrp.ErrJoinClosed):
		httpx.WriteError(ctx, w, "JoinClosed", err.Error(), http.StatusForbidden)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("request join: %w", err))
	default:
		httpx.WriteJSON(ctx, w, http.StatusOK, atgrp_api.OrgAtgrpRequestJoinOutput{
			Status: "admitted", Membership: &ref,
		})

	}
}

// LeaveGroup implements org.atgrp.leaveGroup.
func LeaveGroup(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	did, ok := handlers.CallerAccount(s, w, r, authn.ValidatorMethodServiceAuth)
	if !ok {
		return
	}
	var input atgrp_api.OrgAtgrpLeaveGroupInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	group, ok := httpx.ParseDIDInput(ctx, w, input.Group, "group")
	if !ok {
		return
	}
	err := s.Groups.Leave(ctx, group, did)
	switch {
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteError(ctx, w, "GroupNotFound", "", http.StatusBadRequest)
	case errors.Is(err, atgrp.ErrLastAdmin):
		httpx.WriteInvalidRequest(ctx, w, "the last administrator cannot leave", err)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("leave group: %w", err))
	}
}

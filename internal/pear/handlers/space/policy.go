package space

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// writePolicyError reports whether err is nil, writing the matching proposal
// error (UnsupportedPolicy) or an invalid-request response otherwise.
func writePolicyError(ctx context.Context, w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, spaces.ErrUnsupportedPolicy):
		httpx.WriteError(ctx, w, "UnsupportedPolicy", err.Error(), http.StatusBadRequest)
	case errors.Is(err, spaces.ErrInvalidPolicy):
		httpx.WriteInvalidRequest(ctx, w, "invalid policy", err)
	default:
		httpx.WriteServerError(ctx, w, err)
	}
	return false
}

// marshalPolicyInput re-encodes a generated input's policy union (an untyped
// value) so [spaces.ParsePolicy] can validate it. A missing policy is an error.
func marshalPolicyInput(policy any) (json.RawMessage, error) {
	if policy == nil {
		return nil, errors.New("missing policy")
	}
	return json.Marshal(policy)
}

// UpdateSpace implements com.atproto.space.updateSpace: it replaces the
// space's policy wholesale.
//
// Unlike the proposal's memberspace, habitat's member list is the space's
// permission roles, which other features (orgs, relationships) also own, so a
// migration to another policy does not discard them.
func UpdateSpace(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpaceUpdateSpaceInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	rawPolicy, err := marshalPolicyInput(input.Policy)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "policy is required", err)
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if err := caller.ManageSpace(ctx, spaceURI, authn.ManageUpdate); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	policy, err := spaces.ParsePolicy(rawPolicy)
	if !writePolicyError(ctx, w, err) {
		return
	}
	err = setPolicy(s, ctx, caller, spaceURI, policy)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if errors.Is(err, spaces.ErrUnsupportedPolicy) {
		writePolicyError(ctx, w, err)
		return
	} else if errors.Is(err, atgrp.ErrMembersSpaceFixed) {
		httpx.WriteError(ctx, w, "MembersSpaceFixed", err.Error(), http.StatusBadRequest)
		return
	} else if errors.Is(err, atgrp.ErrWriteForbidden) {
		httpx.WriteError(ctx, w, "NotAuthorized", err.Error(), http.StatusForbidden)
		return
	} else if errors.Is(err, atgrp.ErrInvalidRecord) || errors.Is(err, atgrp.ErrLastAdmin) {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("update space: %w", err))
		return
	}
}

// GetSpace implements com.atproto.space.getSpace.
func GetSpace(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoSpaceGetSpaceParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if err := caller.ManageSpace(ctx, spaceURI, authn.ManageGetSpace); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	policy, err := s.SpacesStore.GetSpacePolicy(ctx, spaceURI)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get space: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpaceGetSpaceOutput{
		Space: spaceURI.AtSpace().String(), Policy: policy,
	})

}

// requireMemberspace writes an error and returns false unless the space uses
// the memberspace policy, the only one with a member list.
func requireMemberspace(
	s *services.Services,
	ctx context.Context,
	w http.ResponseWriter,
	uri habitat_syntax.SpaceURI,
) bool {
	policy, err := s.SpacesStore.GetSpacePolicy(ctx, uri)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return false
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get space policy: %w", err))
		return false
	}
	if policy.Type != spaces.PolicyMemberSpace {
		httpx.WriteInvalidRequest(ctx, w, "space does not use the memberspace policy", nil)
		return false
	}
	return true
}

// setPolicy replaces a space's policy. A group space stays under the group
// policy and is maintained by the group store, which keeps its index entry and
// writers in step; no other space can move to or from a group policy.
func setPolicy(
	s *services.Services,
	ctx context.Context,
	caller authn.Caller,
	uri habitat_syntax.SpaceURI,
	policy spaces.Policy,
) error {
	current, err := s.SpacesStore.GetSpacePolicy(ctx, uri)
	if err != nil {
		return err
	}
	if current.Type != spaces.PolicyAtgrp && policy.Type != spaces.PolicyAtgrp {
		return s.SpaceLifecycle.SetPolicy(ctx, uri, policy)
	}
	if current.Type != policy.Type {
		return fmt.Errorf(
			"%w: a space cannot move to or from a group policy", spaces.ErrUnsupportedPolicy,
		)
	}
	// A group's policy is changed as the group by a session whose authorizer's
	// live roles allow it, or an installed app whose slice does. Any other
	// caller names nobody acting for the group, which the store refuses.
	acting, _ := caller.AsGroupActor()
	return s.Groups.UpdateSpacePolicyAs(ctx, uri, acting.Actor, acting.Scopes, policy)
}

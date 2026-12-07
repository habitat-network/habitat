package pearserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	comatproto "github.com/bluesky-social/indigo/api/atproto"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/recordwire"
	"github.com/habitat-network/habitat/internal/spacepolicy"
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
func marshalPolicyInput(policy json.RawMessage) (json.RawMessage, error) {
	if len(policy) == 0 || string(policy) == "null" {
		return nil, errors.New("missing policy")
	}
	return policy, nil
}

// UpdateSpace implements com.atproto.space.updateSpace: it replaces the
// space's policy wholesale.
//
// Unlike the proposal's memberspace, habitat's member list is the space's
// permission roles, which other features (orgs, relationships) also own, so a
// migration to another policy does not discard them.
func (p *PearServer) UpdateSpace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input recordwire.SpaceUpdateSpaceInput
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
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth),
		authn.WithSpace(spaceURI, spacepolicy.ActionManage),
	).Validate(w, r)
	if !ok {
		return
	}
	policy, err := spaces.ParsePolicy(rawPolicy)
	if !writePolicyError(ctx, w, err) {
		return
	}
	err = p.setPolicy(ctx, credInfo, spaceURI, policy)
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
func (p *PearServer) GetSpace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params spaceGetSpaceParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	caller, err := p.authn.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	if err := caller.ManageSpace(ctx, spaceURI, authn.ManageGetSpace); err != nil {
		p.fail(w, r, err)
		return
	}
	policy, err := p.spacesStore.GetSpacePolicy(ctx, spaceURI)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get space: %w", err))
		return
	}
	// The generated policy union only holds the com.atproto policies, so
	// the policy is written as stored, with its own $type.
	httpx.WriteJSON(ctx, w, struct {
		comatproto.SpaceGetSpace_Output
		Policy spaces.Policy `json:"policy"`
	}{
		SpaceGetSpace_Output: comatproto.SpaceGetSpace_Output{Space: spaceURI.AtSpace().String()},
		Policy:               policy,
	})
}

// requireMemberspace writes an error and returns false unless the space uses
// the memberspace policy, the only one with a member list.
func (p *PearServer) requireMemberspace(
	ctx context.Context,
	w http.ResponseWriter,
	uri habitat_syntax.SpaceURI,
) bool {
	policy, err := p.spacesStore.GetSpacePolicy(ctx, uri)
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
func (p *PearServer) setPolicy(
	ctx context.Context,
	cred *authn.CredentialInfo,
	uri habitat_syntax.SpaceURI,
	policy spaces.Policy,
) error {
	current, err := p.spacesStore.GetSpacePolicy(ctx, uri)
	if err != nil {
		return err
	}
	if current.Type != spaces.PolicyAtgrp && policy.Type != spaces.PolicyAtgrp {
		return p.lifecycle.SetPolicy(ctx, uri, policy)
	}
	if current.Type != policy.Type {
		return fmt.Errorf(
			"%w: a space cannot move to or from a group policy", spaces.ErrUnsupportedPolicy,
		)
	}
	// A group's policy is changed as the group by a session whose authorizer's
	// live roles allow it.
	return p.groups.UpdateSpacePolicyAs(ctx, uri, cred.Authorizer, cred.Scopes, policy)
}

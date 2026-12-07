package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	comatproto "github.com/bluesky-social/indigo/api/atproto"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/recordwire"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// parseSkeyInput parses an optional space key, writing an invalid-request
// response and returning false on a malformed one. An empty key yields the
// zero SpaceKey, which the store replaces with a generated TID.
func parseSkeyInput(
	w http.ResponseWriter,
	r *http.Request,
	skey string,
) (habitat_syntax.SpaceKey, bool) {
	if skey == "" {
		return "", true
	}
	parsed, err := habitat_syntax.ParseSkey(skey)
	if err != nil {
		httpx.WriteInvalidRequest(r.Context(), w, "invalid skey", err)
		return "", false
	}
	return parsed, true
}

// CreateSpace implements com.atproto.space.createSpace: it creates a space
// with the caller as its authority and stores the requested policy.
func (p *PearServer) CreateSpace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth),
	).Validate(w, r)
	if !ok {
		return
	}
	var input recordwire.SpaceCreateSpaceInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	rawPolicy, err := marshalPolicyInput(input.Policy)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "policy is required", err)
		return
	}
	policy, err := spaces.ParsePolicy(rawPolicy)
	if !writePolicyError(ctx, w, err) {
		return
	}
	spaceType, ok := httpx.ParseNSIDInput(ctx, w, input.SpaceType, "space type")
	if !ok {
		return
	}
	if habitat_syntax.IsAtgrpConfigurationSpaceType(spaceType) {
		httpx.WriteInvalidRequest(ctx, w, spaces.ErrReservedSpace.Error(), nil)
		return
	}
	skey, ok := parseSkeyInput(w, r, opt.Val(input.Skey))
	if !ok {
		return
	}

	var uri habitat_syntax.SpaceURI
	if policy.Type == spaces.PolicyAtgrp {
		// Only a group's own account creates its spaces here, through a
		// session whose authorizer's live roles allow it. A subject that isn't
		// a group has no members space.
		uri, err = p.groups.CreateSpaceAs(
			ctx, credInfo.Subject, credInfo.Authorizer, credInfo.Scopes,
			spaceType, skey, policy,
		)
		if errors.Is(err, spaces.ErrSpaceNotFound) {
			httpx.WriteInvalidRequest(ctx, w, "the caller is not a group", err)
			return
		}
		if errors.Is(err, atgrp.ErrWriteForbidden) {
			httpx.WriteError(ctx, w, "NotAuthorized", err.Error(), http.StatusForbidden)
			return
		}
	} else {
		uri, err = p.lifecycle.Create(ctx, credInfo.Subject, spaceType, skey, policy)
	}
	if errors.Is(err, spacepolicy.ErrSpaceAlreadyExists) ||
		errors.Is(err, spaces.ErrSpaceAlreadyExists) {
		httpx.WriteError(ctx, w, "SpaceAlreadyExists", "" /* msg */, http.StatusBadRequest)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("create space: %w", err))
		return
	}
	httpx.WriteJSON(
		ctx,
		w,
		comatproto.SpaceCreateSpace_Output{Space: uri.AtSpace().String()},
	)
}

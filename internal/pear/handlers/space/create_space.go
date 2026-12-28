package space

import (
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
func CreateSpace(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpaceCreateSpaceInput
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
	skey, ok := parseSkeyInput(w, r, input.Skey)
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	subject, ok := caller.Subject()
	if !ok {
		handlers.Fail(w, r, authn.ErrNoCredential)
		return
	}
	// Without a key the space's key isn't known until it is made, so only a
	// grant for any key covers it.
	asked := habitat_syntax.ConstructSpaceURI(subject, spaceType, skey)
	err = caller.ManageSpace(ctx, asked, authn.ManageCreate)
	if errors.Is(err, authn.ErrDenied) && !errors.Is(err, authn.ErrScopeMissing) {
		// There is no space yet whose existence a denial could give away.
		httpx.WriteError(ctx, w, "NotAuthorized", err.Error(), http.StatusForbidden)
		return
	} else if err != nil {
		handlers.Fail(w, r, err)
		return
	}

	var uri habitat_syntax.SpaceURI
	if policy.Type == spaces.PolicyAtgrp {
		// Only a group creates spaces under a group policy, through a
		// session whose authorizer's live roles allow it. The store checks
		// that again with the write, and a subject that isn't a group has
		// no members space.
		session, _ := caller.AsGroupSession()
		uri, err = s.Groups.CreateSpaceAs(
			ctx, subject, session.Authorizer, session.Scopes, spaceType, skey, policy,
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
		uri, err = s.SpaceLifecycle.Create(ctx, subject, spaceType, skey, policy)
	}
	if errors.Is(err, spacepolicy.ErrSpaceAlreadyExists) ||
		errors.Is(err, spaces.ErrSpaceAlreadyExists) {
		httpx.WriteError(ctx, w, "SpaceAlreadyExists", "" /* msg */, http.StatusBadRequest)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("create space: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpaceCreateSpaceOutput{
		Space: uri.AtSpace().String(),
	})
}

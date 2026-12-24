package space

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"gorm.io/gorm"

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

// errSpaceNamed refuses an installed app a space that others already trust.
var errSpaceNamed = errors.New(
	"another space already gives access to whoever may use this one, " +
		"so an installed app may not create it",
)

// createSpace creates asked, or a space with a generated key if it has none,
// as caller, whose [authn.Caller.ManageSpace] allows it.
//
// A relation naming a space stays when that space is deleted. An installed app
// decides who uses a space it creates, so it may not create one that is
// already named: that would let it choose who reads spaces outside its slice.
func createSpace(
	ctx context.Context,
	s *services.Services,
	caller authn.Caller,
	asked habitat_syntax.SpaceURI,
	policy spaces.Policy,
) (uri habitat_syntax.SpaceURI, err error) {
	authority, spaceType, skey := asked.SpaceAuthority(), asked.SpaceType(), asked.SpaceKey()
	create := func(tx *gorm.DB) error {
		if policy.Type != spaces.PolicyAtgrp {
			uri, err = s.SpaceLifecycle.WithTx(tx).Create(ctx, authority, spaceType, skey, policy)
			return err
		}
		// Only a group creates spaces under a group policy, through a
		// session whose authorizer's live roles allow it or an installed
		// app whose slice does. The store checks that again with the write,
		// and a subject that isn't a group has no members space.
		acting, _ := caller.AsGroupActor()
		uri, err = s.Groups.WithTx(tx).CreateSpaceAs(
			ctx, authority, acting.Actor, acting.Scopes, spaceType, skey, policy,
		)
		return err
	}
	if !handlers.IsInstalled(caller) {
		err = create(s.DB)
		return uri, err
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := create(tx); err != nil {
			return err
		}
		// Asked once it is made, so that a space that exists is said to.
		named, err := s.AccessQueries.WithTx(tx).IsNamed(ctx, uri)
		if err != nil {
			return err
		}
		if named {
			return errSpaceNamed
		}
		return nil
	})
	return uri, err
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
	subject, ok := writesAs(caller)
	if !ok {
		handlers.Fail(w, r, authn.ErrNoCredential)
		return
	}
	// Without a key the space's key isn't known until it is made, so only a
	// grant for any key covers it.
	asked := habitat_syntax.ConstructSpaceURI(subject, spaceType, skey)
	err = caller.ManageSpace(ctx, asked, authn.ManageCreate)
	if errors.Is(err, authn.ErrDenied) {
		// There is no space yet whose existence a denial could give away.
		httpx.WriteError(ctx, w, "NotAuthorized", err.Error(), http.StatusForbidden)
		return
	} else if err != nil {
		handlers.Fail(w, r, err)
		return
	}

	uri, err := createSpace(ctx, s, caller, asked, policy)
	switch {
	case errors.Is(err, errSpaceNamed):
		httpx.WriteError(ctx, w, "NotAuthorized", errSpaceNamed.Error(), http.StatusForbidden)
		return
	case policy.Type == spaces.PolicyAtgrp && errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteInvalidRequest(ctx, w, "the caller is not a group", err)
		return
	case policy.Type == spaces.PolicyAtgrp && errors.Is(err, atgrp.ErrWriteForbidden):
		httpx.WriteError(ctx, w, "NotAuthorized", err.Error(), http.StatusForbidden)
		return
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

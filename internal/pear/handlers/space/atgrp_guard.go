package space

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// guardWrites applies the rules a write must pass beyond the caller's
// [authn.Caller.WriteRepo] or [authn.Caller.RemoveFromRepo], the ones that
// need the records themselves. It answers failures on w and returns ok false
// for them.
//
// A group session's writes in one of the group's own spaces under an
// org.atgrp.policy never reach the store directly: they are checked record
// by record against its token and its authorizer's live roles, applied and
// reconciled together, and returned as results with handled set. In a space
// of another authority (an inbox the group invites into, a space hosted
// elsewhere) each record is checked the same way here, and handled is false
// so the caller applies them as usual.
//
// In the group's own spaces under any other policy (a doc's relationspace,
// say) the session is held to WriteRepo alone, which asks whether its token
// and its authorizer may write in the space at all. Checking each collection
// there too waits on the clients: the app's group token names only some of
// the collections it writes in those spaces.
//
// An installed app's writes are checked record by record in every space: no
// client depends on less, and its slice names the collections an admin
// approved.
//
// A member writing in their own name is checked only in a group's
// configuration spaces, where nothing but their confirmation may be written;
// other spaces rely on the policy's write grant.
func guardWrites(
	s *services.Services,
	w http.ResponseWriter,
	r *http.Request,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []spaces.Write,
) (results []spaces.WriteResult, handled, ok bool) {
	ctx := r.Context()
	policy, err := s.SpacesStore.GetSpacePolicy(ctx, space)
	if err != nil && !errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get space policy: %w", err))
		return nil, false, false
	}
	// A space with no row here has no policy this host knows.
	groupPolicy := err == nil && policy.Type == spaces.PolicyAtgrp
	token := scope.Set{}
	if account, isAccount := caller.(authn.Account); isAccount {
		token = account.Scopes
	}
	if acting, ok := caller.AsGroupActor(); ok {
		own := space.SpaceAuthority() == acting.Group
		if groupPolicy && own {
			results, err = s.Groups.ApplyGroupWrites(
				ctx, space, acting.Actor, acting.Scopes, writes,
			)
			if !writeAtgrpError(s, w, r, err) {
				return nil, false, false
			}
			return results, true, true
		}
		if _, isSession := caller.AsGroupSession(); !own || !isSession {
			err = s.Groups.AuthorizeSessionWrites(
				ctx, space, acting.Group, acting.Actor, acting.Scopes, writes,
			)
			if !writeAtgrpError(s, w, r, err) {
				return nil, false, false
			}
		}
		token = acting.Scopes
	}
	if groupPolicy && habitat_syntax.IsAtgrpConfigurationSpaceType(space.SpaceType()) {
		err = s.Groups.AuthorizePersonalRecordWrites(ctx, space, repo, token, writes)
		if !writeAtgrpError(s, w, r, err) {
			return nil, false, false
		}
	}
	return nil, false, true
}

// writeAtgrpError answers err from a group write check on w and reports
// whether there was none.
func writeAtgrpError(s *services.Services, w http.ResponseWriter, r *http.Request, err error) bool {
	ctx := r.Context()
	switch {
	case err == nil:
		return true
	case errors.Is(err, atgrp.ErrWriteForbidden):
		httpx.WriteError(ctx, w, "NotAuthorized", err.Error(), http.StatusForbidden)
	case errors.Is(err, atgrp.ErrInvalidRecord), errors.Is(err, atgrp.ErrRoleInUse),
		errors.Is(err, atgrp.ErrLastAdmin), errors.Is(err, atgrp.ErrMembersSpaceFixed):
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteSpaceNotFound(ctx, w, err)
	case errors.Is(err, spaces.ErrRecordNotFound):
		httpx.WriteRecordNotFound(ctx, w, err)
	case errors.Is(err, spaces.ErrRecordAlreadyExists):
		httpx.WriteRecordAlreadyExists(ctx, w, err)
	default:
		httpx.WriteServerError(ctx, w, fmt.Errorf("group write: %w", err))
	}
	return false
}

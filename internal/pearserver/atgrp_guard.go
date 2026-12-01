package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// guardAtgrpWrites applies the Atmosphere Groups write rules to writes in a
// space under an org.atgrp.policy. It answers failures on w and returns
// ok false for them.
//
// A group session (the group is the writer) never reaches the store directly:
// its writes are checked against the token and its authorizer's live roles,
// applied and reconciled together, and returned as results with handled set.
// A member writing in their own name is checked only in the group's
// configuration spaces, where nothing but their confirmation may be written;
// other spaces rely on the policy's write grant, and handled is false so the
// caller applies the writes as usual.
func (p *PearServer) guardAtgrpWrites(
	w http.ResponseWriter,
	r *http.Request,
	cred *authn.CredentialInfo,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []spaces.Write,
) (results []spaces.WriteResult, handled, ok bool) {
	ctx := r.Context()
	policy, err := p.spacesStore.GetSpacePolicy(ctx, space)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		return nil, false, true
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get space policy: %w", err))
		return nil, false, false
	}
	if policy.Type != spaces.PolicyAtgrp {
		return nil, false, true
	}
	if repo == space.SpaceAuthority() {
		if cred.Method != authn.ValidatorMethodOAuth {
			httpx.WriteError(ctx, w, "NotAuthorized",
				"a group writes only through a group OAuth session", http.StatusForbidden)
			return nil, false, false
		}
		results, err = p.groups.ApplyGroupWrites(ctx, space, cred.Authorizer, cred.Scopes, writes)
		if !p.writeAtgrpError(w, r, err) {
			return nil, false, false
		}
		return results, true, true
	}
	if habitat_syntax.IsAtgrpConfigurationSpaceType(space.SpaceType()) {
		err = p.groups.AuthorizePersonalRecordWrites(ctx, space, cred.Subject, cred.Scopes, writes)
		if !p.writeAtgrpError(w, r, err) {
			return nil, false, false
		}
	}
	return nil, false, true
}

// writeAtgrpError answers err from a group write check on w and reports
// whether there was none.
func (p *PearServer) writeAtgrpError(w http.ResponseWriter, r *http.Request, err error) bool {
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

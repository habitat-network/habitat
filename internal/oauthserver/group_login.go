package oauthserver

import (
	"context"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/httpx"
)

// Groups is how the OAuth server treats Atmosphere Groups: a group signs in
// through one of its members, who may authorize a session up to the access
// their roles hold.
type Groups interface {
	// IsGroup reports whether did is a group account.
	IsGroup(ctx context.Context, did syntax.DID) (bool, error)
	// IsMember reports whether actor is a confirmed member of group.
	IsMember(ctx context.Context, group, actor syntax.DID) (bool, error)
	// About returns the group's public profile.
	About(ctx context.Context, group syntax.DID) (atgrp_api.OrgAtgrpAbout, error)
	// AuthorizeGroupScopes returns the requested scopes that actor's roles
	// hold in group.
	AuthorizeGroupScopes(
		ctx context.Context, group, actor syntax.DID, requested []string,
	) ([]string, error)
}

// isGroupAccount reports whether did is a group of either kind, so signs in
// through one of its members rather than directly.
func (o *OAuthServer) isGroupAccount(ctx context.Context, did syntax.DID) (bool, error) {
	if o.groups != nil {
		isGroup, err := o.groups.IsGroup(ctx, did)
		if err != nil || isGroup {
			return isGroup, err
		}
	}
	return o.opensocialStore.IsOrg(ctx, did)
}

// groupProfile returns the profile of a group of either kind for the sign-in
// page.
func (o *OAuthServer) groupProfile(ctx context.Context, group syntax.DID) (any, error) {
	if o.groups != nil {
		isGroup, err := o.groups.IsGroup(ctx, group)
		if err != nil {
			return nil, err
		}
		if isGroup {
			return o.groups.About(ctx, group)
		}
	}
	return o.opensocialStore.GetProfile(ctx, group)
}

// grantableScopes returns the scopes a session for subject may carry. A group
// session is limited to what its authorizer's roles hold, and is refused if
// nothing requested remains. Every other session gets what it requested.
func (o *OAuthServer) grantableScopes(
	ctx context.Context,
	w http.ResponseWriter,
	subject, authorizer syntax.DID,
	requested []string,
) ([]string, bool) {
	if o.groups == nil || authorizer == "" || len(requested) == 0 {
		return requested, true
	}
	isGroup, err := o.groups.IsGroup(ctx, subject)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to check group: %w", err))
		return nil, false
	}
	if !isGroup {
		return requested, true
	}
	granted, err := o.groups.AuthorizeGroupScopes(ctx, subject, authorizer, requested)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to narrow scopes: %w", err))
		return nil, false
	}
	if len(granted) == 0 {
		httpx.WriteUnauthorized(ctx, w, "your roles grant none of the requested access", nil)
		return nil, false
	}
	return granted, true
}

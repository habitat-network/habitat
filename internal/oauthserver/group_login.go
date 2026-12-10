package oauthserver

import (
	"context"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/scope"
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
	// RecordAppAccess notes that clientID was approved to act as group with
	// scopes, for display.
	RecordAppAccess(
		ctx context.Context, group syntax.DID, clientID string, scopes []string,
	) error
}

// isGroupAccount reports whether did is a group, so signs in through one of
// its members rather than directly.
func (o *OAuthServer) isGroupAccount(ctx context.Context, did syntax.DID) (bool, error) {
	if o.groups == nil {
		return false, nil
	}
	return o.groups.IsGroup(ctx, did)
}

// grantableScopes returns the scopes a session for subject may carry. A group
// session is limited to what its authorizer's roles hold, and is refused if
// nothing requested remains. Its mcp_* scopes are kept whatever the roles:
// they reach the authorizer's own connected servers, which any current
// member may grant. Every other session gets what it requested.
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
	var mcp, others []string
	for _, s := range requested {
		if _, ok, err := scope.ParseMCP(s); ok && err == nil {
			mcp = append(mcp, s)
		} else {
			others = append(others, s)
		}
	}
	var granted []string
	if len(others) > 0 {
		granted, err = o.groups.AuthorizeGroupScopes(ctx, subject, authorizer, others)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to narrow scopes: %w", err))
			return nil, false
		}
	}
	granted = append(granted, mcp...)
	if len(granted) == 0 {
		httpx.WriteUnauthorized(ctx, w, "your roles grant none of the requested access", nil)
		return nil, false
	}
	return granted, true
}

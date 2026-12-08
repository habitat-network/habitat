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
// session is limited to what its authorizer's roles hold, and is refused
// unless that leaves it some access to act with: a group session that only
// identifies the group is never issued. Every other session gets what it
// requested.
func (o *OAuthServer) grantableScopes(
	ctx context.Context,
	w http.ResponseWriter,
	subject, authorizer syntax.DID,
	requested []string,
) ([]string, bool) {
	if o.groups == nil || authorizer == "" {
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
	if !grantsAccess(granted, subject) {
		httpx.WriteUnauthorized(ctx, w, "your roles grant none of the requested access", nil)
		return nil, false
	}
	return granted, true
}

// grantsAccess reports whether scopes, granted by subject, let a session do
// anything in a space or call any method, rather than only identify its
// account.
func grantsAccess(scopes []string, subject syntax.DID) bool {
	return len(scope.Granted(scopes, subject).Scopes()) > 0
}

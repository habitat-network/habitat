package authorize

import (
	"context"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/web"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/scope"
)

// Groups is how authorization treats Atmosphere Groups: a group signs in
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
	// AllowsCredential reports whether actor's roles in group permit action on
	// connection of provider; connection "" asks about every connection.
	AllowsCredential(
		ctx context.Context,
		group, actor syntax.DID,
		provider, connection string,
		action scope.CredentialAction,
	) (bool, error)
	// RecordAppAccess notes that clientID was approved to act as group with
	// scopes, for display.
	RecordAppAccess(
		ctx context.Context, group syntax.DID, clientID string, scopes []string,
	) error
}

// isGroupAccount reports whether did is a group, so signs in through one of
// its members rather than directly.
func (s *Service) isGroupAccount(ctx context.Context, did syntax.DID) (bool, error) {
	return s.groups.IsGroup(ctx, did)
}

// RecordAppAccess returns what [oauthserver.Hooks] does once a code is exchanged:
// for a session for a group, it notes that the client may act as it. It isn't a
// method, since the server is there before the Service.
func RecordAppAccess(groups Groups) func(
	ctx context.Context, subject syntax.DID, clientID string, scopes []string,
) error {
	return func(
		ctx context.Context, subject syntax.DID, clientID string, scopes []string,
	) error {
		isGroup, err := groups.IsGroup(ctx, subject)
		if err != nil {
			return fmt.Errorf("failed to check group: %w", err)
		}
		if !isGroup {
			return nil
		}
		if err := groups.RecordAppAccess(ctx, subject, clientID, scopes); err != nil {
			return fmt.Errorf("failed to grant app access: %w", err)
		}
		return nil
	}
}

// grantableScopes returns the scopes a session for subject may carry. A group
// session is limited to what its authorizer's roles hold, and is refused if
// nothing requested remains; a requested credential scope whose provider no
// granted scope names is withheld. Every other session gets what it
// requested, less credential scopes, which only a group holds. A non-nil
// response means stop.
func (s *Service) grantableScopes(
	ctx context.Context,
	subject, authorizer syntax.DID,
	requested []string,
) (connections.Grantable, *web.Response) {
	personal := connections.Grantable{Granted: connections.WithoutCredentials(requested)}
	if authorizer == "" || len(requested) == 0 {
		return personal, nil
	}
	isGroup, err := s.groups.IsGroup(ctx, subject)
	if err != nil {
		return connections.Grantable{}, web.Abortf(
			http.StatusInternalServerError,
			"failed to check group: %w",
			err,
		)
	}
	if !isGroup {
		return personal, nil
	}
	granted, err := s.groups.AuthorizeGroupScopes(ctx, subject, authorizer, requested)
	if err != nil {
		return connections.Grantable{}, web.Abortf(
			http.StatusInternalServerError,
			"failed to narrow scopes: %w",
			err,
		)
	}
	if len(granted) == 0 {
		return connections.Grantable{}, web.Abortf(
			http.StatusUnauthorized,
			"your roles grant none of the requested access",
		)
	}
	return connections.Grantable{
		Granted:  granted,
		Withheld: connections.Withheld(requested, granted),
	}, nil
}

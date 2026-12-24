package oauthserver

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/web"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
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
	// HasAppAccess reports whether group has approved clientID: it has the
	// app-access record RecordAppAccess writes.
	HasAppAccess(ctx context.Context, group syntax.DID, clientID string) (bool, error)
}

// isGroupAccount reports whether did is a group, so signs in through one of
// its members rather than directly.
func (o *OAuthServer) isGroupAccount(ctx context.Context, did syntax.DID) (bool, error) {
	return o.groups.IsGroup(ctx, did)
}

// grantable is the split of a request's scopes for one session.
type grantable struct {
	// Granted is what the session may carry.
	Granted []string
	// Withheld is the requested credential scopes the authorizer's roles do
	// not allow at all.
	Withheld []string
}

// grantableScopes returns the scopes a session for subject may carry. A group
// session is limited to what its authorizer's roles hold, and is refused if
// nothing requested remains; a requested credential scope whose provider no
// granted scope names is withheld. Every other session gets what it
// requested, less credential scopes, which only a group holds. A non-nil
// response means stop.
func (o *OAuthServer) grantableScopes(
	ctx context.Context,
	subject, authorizer syntax.DID,
	requested []string,
) (grantable, *web.Response) {
	personal := grantable{Granted: withoutCredentialScopes(requested)}
	if authorizer == "" || len(requested) == 0 {
		return personal, nil
	}
	isGroup, err := o.groups.IsGroup(ctx, subject)
	if err != nil {
		return grantable{}, web.Abortf(
			http.StatusInternalServerError,
			"failed to check group: %w",
			err,
		)
	}
	if !isGroup {
		return personal, nil
	}
	granted, err := o.groups.AuthorizeGroupScopes(ctx, subject, authorizer, requested)
	if err != nil {
		return grantable{}, web.Abortf(
			http.StatusInternalServerError,
			"failed to narrow scopes: %w",
			err,
		)
	}
	if len(granted) == 0 {
		return grantable{}, web.Abortf(
			http.StatusUnauthorized,
			"your roles grant none of the requested access",
		)
	}
	return grantable{Granted: granted, Withheld: withheldCredentialScopes(requested, granted)}, nil
}

// withheldCredentialScopes returns the requested credential scopes whose
// provider no granted scope names.
func withheldCredentialScopes(requested, granted []string) []string {
	held := map[string]bool{}
	for _, raw := range granted {
		for _, provider := range credentialProviders(raw) {
			held[provider] = true
		}
	}
	var withheld []string
	for _, raw := range requested {
		providers := credentialProviders(raw)
		if len(providers) > 0 &&
			!slices.ContainsFunc(providers, func(p string) bool { return held[p] }) {
			withheld = append(withheld, raw)
		}
	}
	return withheld
}

// withoutCredentialScopes returns scopes less every credential scope.
func withoutCredentialScopes(scopes []string) []string {
	if scopes == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(scopes), func(raw string) bool {
		return strings.HasPrefix(raw, credentialScopePrefix)
	})
}

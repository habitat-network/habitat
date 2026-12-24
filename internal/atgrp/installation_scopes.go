package atgrp

import (
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/scope"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ErrInstallationScope is returned for a scope an installed app can never
// hold.
var ErrInstallationScope = errors.New("not available to an installed app")

// CheckInstallationScopes returns ErrInstallationScope, naming the scope, for
// the first of requested an installation on group can never hold. An empty
// group skips only the check of which authority a scope names.
func CheckInstallationScopes(group syntax.DID, requested []string) error {
	for _, raw := range requested {
		// atproto only identifies the session; it grants nothing.
		if raw == "atproto" {
			continue
		}
		parsed, err := scope.Parse(raw, group)
		if err != nil {
			return fmt.Errorf("%w: %q: %w", ErrInstallationScope, raw, err)
		}
		// A scope that grants no operation, such as a write on every space
		// type without collections, is a mistake in the app too.
		refused := len(parsed) == 0
		for _, s := range parsed {
			refused = refused || !installationMayHold(group, s)
		}
		if refused {
			return fmt.Errorf("%w: %q", ErrInstallationScope, raw)
		}
	}
	return nil
}

// installationPermissions is what stored scopes grant an installation on
// group. It drops whatever CheckInstallationScopes would refuse, and grants
// nothing without a group.
func installationPermissions(group syntax.DID, stored []string) scope.Set {
	if group == "" {
		return scope.Set{}
	}
	var held []scope.Scope
	for _, s := range groupPermissions(group, stored).Scopes() {
		if installationMayHold(group, s) {
			held = append(held, s)
		}
	}
	return scope.NewSet(held...)
}

// installationMayHold reports whether an installation on group may hold s. An
// installation outlives its approver, so it is held to less than an admin's
// session. An empty group accepts any one named authority.
func installationMayHold(group syntax.DID, s scope.Scope) bool {
	switch s := s.(type) {
	case scope.Space:
		// Only the group's own spaces, never ones it may read elsewhere.
		if s.Authority == scope.Any ||
			group != "" && s.Authority != scope.Selector(group) {
			return false
		}
		switch s.Action {
		case scope.ActionRead, scope.ActionReadSelf:
			return !s.Manage
		case scope.ActionCreate, scope.ActionUpdate, scope.ActionDelete:
			// Writing or managing. No app changes roles, members or its own
			// access, and a wildcard type covers the spaces that hold them.
			return s.Type != scope.Any &&
				!habitat_syntax.IsAtgrpConfigurationSpaceType(syntax.NSID(s.Type))
		default:
			return false
		}
	case scope.Credential:
		// Credentials of named providers, for use only.
		switch s.Action {
		case scope.CredentialProxy, scope.CredentialToken, scope.CredentialVerify:
			return s.Provider != scope.Any
		default:
			return false
		}
	default:
		// Including rpc: scopes, which would add nothing: pear decides method
		// calls by the spaces the caller may manage.
		return false
	}
}

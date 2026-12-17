package atgrp

import (
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/scope"
)

// wildcard is the canAssign entry that delegates every role.
const wildcard = "*"

// groupPermissions is what scopes, granted by group, permit: a token's scopes
// or a stored role's or policy's permissions. Those were validated when they
// were issued or written (see parseGroupScope), so one that no longer parses
// grants nothing.
func groupPermissions(group syntax.DID, scopes []string) scope.Set {
	return scope.Granted(scopes, group)
}

// withoutCredentials drops credential: scopes from scopes. A role's or space
// policy's own permissions never grant them: only a role's
// network.habitat.credential.rolePolicy record does.
func withoutCredentials(scopes []scope.Scope) []scope.Scope {
	var out []scope.Scope
	for _, s := range scopes {
		switch s.(type) {
		case scope.Credential:
		default:
			out = append(out, s)
		}
	}
	return out
}

// parseGroupScope parses a permission written into a role or space policy,
// which can't hold credential: scopes (see [withoutCredentials]); requested
// scopes are parsed with [groupPermissions].
// Groups grant space: and rpc: permissions, directly or by include:.
func parseGroupScope(group syntax.DID, raw string) ([]scope.Scope, error) {
	parsed, err := scope.Parse(raw, group)
	if err != nil {
		return nil, err
	}
	for _, s := range parsed {
		switch s.(type) {
		case scope.Space, scope.RPC:
		default:
			return nil, fmt.Errorf("%w %q: not a group permission", scope.ErrMalformed, raw)
		}
	}
	return parsed, nil
}

// offeredToSessions reports whether this host offers s to a group session,
// whatever the authorizer's roles hold.
func offeredToSessions(s scope.Scope) bool {
	switch s := s.(type) {
	case scope.RPC:
		// Join-request queues and moderation are not offered by this host.
		method := string(s.Method)
		return !strings.HasPrefix(method, "org.atgrp.mod.") &&
			method != "org.atgrp.listJoinRequests" &&
			method != "org.atgrp.denyJoinRequest" &&
			method != "org.atgrp.cancelJoinRequest"
	case scope.Space:
		if s.Manage {
			return true
		}
		switch s.Collection {
		case "com.atproto.label.record", "org.atgrp.labeler":
			return false
		case scope.Selector(MembershipCollection):
			// Invite redemption and personal leave manage membership creation
			// and deletion; group sessions edit existing roles.
			return s.Action == scope.ActionUpdate
		}
		return true
	case scope.Credential:
		// Managing credentials is for members acting as themselves.
		return s.Action != scope.CredentialManage
	default:
		return false
	}
}

// narrowScopes writes the operations a group session is offered as scopes.
func narrowScopes(group syntax.DID, allowed []scope.Scope) []string {
	var offered []scope.Scope
	for _, s := range allowed {
		if offeredToSessions(s) {
			offered = append(offered, s)
		}
	}
	return scope.Format(offered, group)
}

package atgrp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/scope"
	atgrp_policy "github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Access is the current union of a member's declared roles. Membership does
// not require confirmation or a nonempty set of roles.
type Access struct {
	Member      bool
	Roles       []string
	Permissions scope.Set
	group       syntax.DID
	assignable  map[string]bool
}

var _ atgrp_policy.Roles = (*Store)(nil)

// MemberRoles implements the Atmosphere Groups policy's live role source.
// Confirmation is for the roster, and defaults are selected only on admission.
func (s *Store) MemberRoles(
	ctx context.Context, group, member syntax.DID,
) ([]atgrp_policy.RoleID, error) {
	access, err := s.LoadAccess(ctx, group, member)
	if err != nil {
		return nil, err
	}
	var held []atgrp_policy.RoleID
	for _, id := range access.Roles {
		held = append(held, atgrp_policy.RoleID(id))
	}
	return held, nil
}

// LoadAccess reads current access from the group-authored membership and role
// records. Never use the implicit group account as the authorizer of a group
// OAuth token.
func (s *Store) LoadAccess(ctx context.Context, group, actor syntax.DID) (Access, error) {
	if group == "" || actor == "" {
		return Access{}, nil
	}
	if actor == group {
		return Access{
			Member: true, group: group, Permissions: scope.All(),
			assignable: map[string]bool{wildcard: true},
		}, nil
	}
	membership, err := s.GetMembership(ctx, group, actor)
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return Access{}, nil
	} else if err != nil {
		return Access{}, err
	}
	return s.loadRoles(ctx, group, membership.Roles)
}

func (s *Store) loadRoles(ctx context.Context, group syntax.DID, ids []string) (Access, error) {
	access := Access{Member: true, group: group, assignable: make(map[string]bool)}
	var uris []habitat_syntax.SpaceRecordURI
	for _, id := range ids {
		for _, collection := range []syntax.NSID{RoleCollection, CredentialRolePolicyCollection} {
			uris = append(uris, habitat_syntax.ConstructSpaceRecordURI(
				MembersSpace(group), group, collection, syntax.RecordKey(id),
			))
		}
	}
	if len(uris) == 0 {
		return access, nil
	}
	records, err := s.spaces.GetRecords(ctx, uris)
	if err != nil {
		return Access{}, fmt.Errorf("get roles: %w", err)
	}
	policies := make(map[string][]scope.Scope)
	for _, record := range records {
		if record.Collection == CredentialRolePolicyCollection {
			policies[record.Rkey.String()] = credentialPolicyScopes(group, &record)
		}
	}
	for _, record := range records {
		if record.Collection != RoleCollection {
			continue
		}
		role, err := readRole(&record)
		if err != nil {
			return Access{}, err
		}
		access.Roles = append(access.Roles, record.Rkey.String())
		access.Permissions = access.Permissions.With(
			withoutCredentials(groupPermissions(group, role.Permissions).Scopes())...)
		// A policy counts only beside its role: one left behind by a deleted
		// role is never fetched into this loop.
		access.Permissions = access.Permissions.With(policies[record.Rkey.String()]...)
		for _, assignable := range role.CanAssign {
			if assignable == wildcard || ValidRoleID(assignable) {
				access.assignable[assignable] = true
			}
		}
	}
	slices.Sort(access.Roles)
	return access, nil
}

// CanAssignRole checks the role delegation union, including a literal "*"
// requested when editing another role's canAssign.
func (a Access) CanAssignRole(role string) bool {
	return a.Member && (a.assignable[wildcard] || a.assignable[role])
}

// CanChangeRoles requires authority over every role added or removed.
func (a Access) CanChangeRoles(current, next []string) bool {
	if !a.Member {
		return false
	}
	for _, role := range current {
		if !slices.Contains(next, role) && !a.CanAssignRole(role) {
			return false
		}
	}
	for _, role := range next {
		if !slices.Contains(current, role) && !a.CanAssignRole(role) {
			return false
		}
	}
	return true
}

func (a Access) canRecover(members habitat_syntax.SpaceURI, policy spaces.Policy) bool {
	if !a.CanAssignRole(wildcard) {
		return false
	}
	permissions := a.SpacePermissions(members, policy)
	return permissions.AllowsRecord(members, RoleCollection, scope.ActionCreate) &&
		permissions.AllowsRecord(members, RoleCollection, scope.ActionUpdate) &&
		permissions.AllowsRecord(members, MembershipCollection, scope.ActionUpdate)
}

// PersonalSpaceAccess applies grants for a member acting as themselves. Public
// read does not grant write and role grants don't cross group boundaries.
func (a Access) PersonalSpaceAccess(
	space habitat_syntax.SpaceURI,
	policy spaces.Policy,
) (read, write bool) {
	if policy.Type != spaces.PolicyAtgrp {
		return false, false
	}
	read = policy.PublicRead
	if !a.Member || space.SpaceAuthority() != a.group {
		return read, false
	}
	if a.Permissions.IsAll() {
		return true, true
	}
	for _, grant := range policy.Grants {
		if slices.Contains(a.Roles, grant.Role) {
			read = read || grant.Read
			write = write || grant.Write
		}
	}
	return read, write
}

// SpacePermissions combines group-wide permissions with the current per-space
// policy grants. The per-space contribution cannot apply outside this space,
// authorize creation of other spaces, or authorize RPCs.
func (a Access) SpacePermissions(
	space habitat_syntax.SpaceURI,
	policy spaces.Policy,
) scope.Set {
	return a.Permissions.With(a.spacePermissions(space, policy)...)
}

func (a Access) spacePermissions(
	space habitat_syntax.SpaceURI, policy spaces.Policy,
) []scope.Scope {
	if !a.Member || policy.Type != spaces.PolicyAtgrp || space.SpaceAuthority() != a.group {
		return nil
	}
	var out []scope.Scope
	for _, grant := range policy.Grants {
		if !slices.Contains(a.Roles, grant.Role) {
			continue
		}
		parsed := groupPermissions(a.group, grant.Permissions)
		for _, perm := range parsed.Scopes() {
			if bound, ok := bindPolicyPermission(space, perm); ok {
				out = append(out, bound)
			}
		}
	}
	return out
}

// bindPolicyPermission narrows a per-space policy's permission to that space.
// A policy cannot grant RPCs or creating other spaces.
func bindPolicyPermission(space habitat_syntax.SpaceURI, perm scope.Scope) (scope.Space, bool) {
	s, ok := perm.(scope.Space)
	if !ok || s.Manage && s.Action == scope.ActionCreate {
		return scope.Space{}, false
	}
	bound := scope.InSpace(space, s.Action, s.Manage)
	bound.Collection = s.Collection
	return bound, scope.Covers(s, bound)
}

// AuthorizeGroupScopes returns the intersection of the requested scopes and
// the authorizer's current role union, and any MCP scopes requested, which
// every member holds. Use the returned scopes as the token's
// ceiling at issuance, then apply this same ceiling or concrete operation
// checks again against live roles at request time.
func (s *Store) AuthorizeGroupScopes(
	ctx context.Context, group, actor syntax.DID, requested []string,
) ([]string, error) {
	if actor == "" || actor == group {
		return nil, nil
	}
	access, err := s.LoadAccess(ctx, group, actor)
	if err != nil || !access.Member {
		return nil, err
	}
	held := access.Permissions.Scopes()
	wanted := groupPermissions(group, requested).Scopes()
	if slices.ContainsFunc(wanted, func(s scope.Scope) bool {
		_, ok := s.(scope.Space)
		return ok
	}) {
		// Publishing the policy creates a group-authored record in every
		// canonical space, even when it is absent from the space index.
		uris, err := s.spaces.ListSpaces(ctx, group, &group, nil)
		if err != nil {
			return nil, err
		}
		for _, uri := range uris {
			policy, err := s.spaces.GetSpacePolicy(ctx, uri)
			if errors.Is(err, spaces.ErrSpaceNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			held = append(held, access.spacePermissions(uri, policy)...)
		}
	}
	var scopes []string
	for _, raw := range requested {
		// Every member holds the MCP scopes.
		if raw == "atproto" || scope.IsMCP(raw) {
			scopes = append(scopes, raw)
			continue
		}
		parts := groupPermissions(group, []string{raw}).Scopes()
		if len(parts) == 0 {
			continue
		}
		if fullyOffered(group, parts, held) {
			// The token carries its scopes, so a scope held in full stays as
			// requested: a permission set expands to hundreds of operations.
			// A session acts only where the token and the authorizer's live
			// roles both allow, so keeping any authority grants nothing more.
			scopes = append(scopes, raw)
			continue
		}
		scopes = append(scopes, narrowScopes(group, scope.Intersect(parts, held))...)
	}
	return dedupe(scopes), nil
}

// fullyOffered reports whether this host offers every one of parts to a
// group session and held covers each of them but its methods, space operations
// in group's own spaces. RPC parts need no role here: a session calls a method
// only when its authorizer's live roles allow it too (see
// [Store.SessionPermissions]).
func fullyOffered(group syntax.DID, parts, held []scope.Scope) bool {
	set := scope.NewSet(held...)
	for _, p := range parts {
		if !offeredToSessions(p) {
			return false
		}
		switch sp := p.(type) {
		case scope.RPC:
			continue
		case scope.Space:
			if sp.Authority == scope.Any {
				sp.Authority = scope.Selector(group)
				p = sp
			}
		}
		if !set.Allows(p) {
			return false
		}
	}
	return true
}

// dedupe drops repeats from scopes, keeping the first of each.
func dedupe(scopes []string) []string {
	seen := map[string]bool{}
	out := scopes[:0]
	for _, s := range scopes {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// SessionPermissions returns what a group session may do right now: the
// operations both its token and the current roles of authorizer, the member
// who authorized it, permit. For one of group's own spaces under a group
// policy, the roles include that policy's grants in space; pass an empty
// space for what holds group-wide.
//
// A session without an authorizer, authorized by the group account itself, or
// whose authorizer is no longer a member holds nothing. Record-level rules
// that need the write itself (last admin, role in use, a put resolving to a
// create) stay with [Store.ApplyGroupWrites].
func (s *Store) SessionPermissions(
	ctx context.Context,
	group, authorizer syntax.DID,
	token scope.Set,
	space habitat_syntax.SpaceURI,
) (scope.Set, error) {
	if authorizer == "" || authorizer == group {
		return scope.Set{}, nil
	}
	actor, err := s.LoadAccess(ctx, group, authorizer)
	if err != nil {
		return scope.Set{}, fmt.Errorf("load authorizer access: %w", err)
	}
	if !actor.Member {
		return scope.Set{}, nil
	}
	live := actor.Permissions
	if space != "" && space.SpaceAuthority() == group {
		policy, err := s.spaces.GetSpacePolicy(ctx, space)
		switch {
		case errors.Is(err, spaces.ErrSpaceNotFound):
			// A space not made yet has no grants of its own.
		case err != nil:
			return scope.Set{}, fmt.Errorf("get space policy: %w", err)
		default:
			live = actor.SpacePermissions(space, policy)
		}
	}
	return scope.NewSet(scope.Intersect(token.Scopes(), live.Scopes())...), nil
}

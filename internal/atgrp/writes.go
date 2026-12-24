package atgrp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	ErrWriteForbidden = errors.New("group record write is not authorized")
	ErrRoleInUse      = errors.New("role is still used by a membership or space policy")
)

// GroupWritePlan describes the checks the caller must make after applying
// writes. Both checks and writes belong to the same WithGroupTx, so a failed
// check rolls back the whole batch. Reconcile affected writers before commit.
type GroupWritePlan struct {
	ChangedMembers []syntax.DID
	ChangedRoles   bool
	deletedRoles   []string
	// unpolicedRoles are created without a policy write in the batch: any
	// policy already stored under their ID is an orphan and is deleted.
	unpolicedRoles []string
	keepAdmin      bool
}

// AuthorizeGroupRecordWrites checks group-authored writes against the issued
// token ceiling and against one pre-write snapshot of the actor's live access.
// The caller must authenticate the group and actor first.
func (s *Store) AuthorizeGroupRecordWrites(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	actor groupactor.Actor,
	token scope.Set,
	writes []spaces.Write,
) (GroupWritePlan, error) {
	var plan GroupWritePlan
	group := space.SpaceAuthority()
	if !namesActor(group, actor) {
		return plan, fmt.Errorf("%w: missing group session authorizer", ErrWriteForbidden)
	}
	policy, err := s.spaces.GetSpacePolicy(ctx, space)
	if err != nil {
		return plan, err
	}
	if policy.Type != spaces.PolicyAtgrp {
		return plan, fmt.Errorf("%w: not a group policy", ErrWriteForbidden)
	}
	access, err := s.LoadActorAccess(ctx, group, actor)
	if err != nil {
		return plan, err
	}
	if !access.actsForGroup() {
		return plan, fmt.Errorf("%w: actor may no longer act for the group", ErrWriteForbidden)
	}
	live := access.SpacePermissions(space, policy)
	check := recordWriteCheck{
		store: s, group: group, space: space, policy: policy, actor: access,
		createdRoles: make(map[string]bool),
		policyWrites: make(map[string]spaces.Write),
	}
	seen := make(map[[2]string]bool)
	for _, write := range writes {
		action := scope.Action(write.Action)
		if !live.AllowsRecord(space, write.Collection, action) ||
			!token.AllowsRecord(space, write.Collection, action) {
			return plan, fmt.Errorf(
				"%w: insufficient scope for %s",
				ErrWriteForbidden,
				write.Collection,
			)
		}
		if err := checkRecordLocation(space, write.Collection); err != nil {
			return plan, err
		}
		if write.Collection != RoleCollection && write.Collection != MembershipCollection &&
			write.Collection != CredentialRolePolicyCollection {
			continue
		}
		path := [2]string{write.Collection.String(), write.Rkey.String()}
		if seen[path] {
			return plan, fmt.Errorf(
				"%w: duplicate role, role policy or membership write", ErrInvalidRecord)
		}
		seen[path] = true
		if write.Collection == RoleCollection && write.Action == spaces.WriteCreate {
			check.createdRoles[write.Rkey.String()] = true
		}
		if write.Collection == CredentialRolePolicyCollection {
			check.policyWrites[write.Rkey.String()] = write
		}
	}
	for _, write := range writes {
		switch write.Collection {
		case RoleCollection:
			if err := check.role(ctx, write); err != nil {
				return plan, err
			}
			plan.ChangedRoles = true
			id := write.Rkey.String()
			switch write.Action {
			case spaces.WriteDelete:
				plan.deletedRoles = append(plan.deletedRoles, id)
			case spaces.WriteCreate:
				if _, ok := check.policyWrites[id]; !ok {
					plan.unpolicedRoles = append(plan.unpolicedRoles, id)
				}
			}
		case CredentialRolePolicyCollection:
			if err := check.rolePolicy(ctx, write); err != nil {
				return plan, err
			}
		case MembershipCollection:
			member, err := check.membership(ctx, write)
			if err != nil {
				return plan, err
			}
			plan.ChangedMembers = append(plan.ChangedMembers, member)
		case "org.atgrp.config":
			if write.Rkey != "self" || write.Action == spaces.WriteDelete {
				return plan, fmt.Errorf("%w: group config must stay at self", ErrWriteForbidden)
			}
			var config atgrp_api.OrgAtgrpConfig
			if err := decodeWrite(write, &config); err != nil {
				return plan, err
			}
			if config.JoinPolicy != "invite" {
				return plan, fmt.Errorf(
					"%w: this host supports invite-only joining",
					ErrWriteForbidden,
				)
			}
		case "org.atgrp.about":
			if write.Rkey != "self" {
				return plan, fmt.Errorf("%w: group about record must use self", ErrInvalidRecord)
			}
		}
	}
	if plan.ChangedRoles || len(plan.ChangedMembers) > 0 {
		plan.keepAdmin, err = s.hasRecoveryMember(ctx, group, "", policy)
	}
	return plan, err
}

// AuthorizeSessionWrites checks writes that actor makes to the group's repo
// in a space of another authority: someone's inbox, where the group writes
// its invites, or any space on this host or another that lets the group
// write. It also checks an installation's in the group's own spaces that are
// not under a group policy. Each record must be one that both token and the
// actor's live access allow in space; a put, which is not resolved here, must
// be allowed as a create and as an update. An installation may also write no
// protocol record outside the space the protocol keeps it in, as under a group
// policy; a member's session is held to its scopes alone. The group's own
// spaces under a group policy go through [Store.ApplyGroupWrites] instead.
func (s *Store) AuthorizeSessionWrites(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	group syntax.DID,
	actor groupactor.Actor,
	token scope.Set,
	writes []spaces.Write,
) error {
	held, err := s.SessionPermissions(ctx, group, actor, token, space)
	if err != nil {
		return err
	}
	_, installed := actor.(groupactor.Installation)
	for _, write := range writes {
		if installed {
			if err := checkRecordLocation(space, write.Collection); err != nil {
				return err
			}
		}
		actions := []scope.Action{scope.Action(write.Action)}
		if write.Action == spaces.WritePut {
			actions = []scope.Action{scope.ActionCreate, scope.ActionUpdate}
		}
		for _, action := range actions {
			if !held.AllowsRecord(space, write.Collection, action) {
				return fmt.Errorf(
					"%w: insufficient scope for %s", ErrWriteForbidden, write.Collection,
				)
			}
		}
	}
	return nil
}

// AuthorizePersonalRecordWrites checks token, a personal OAuth token's
// scopes, against the member's live write access. In the members space, only
// the member's own confirmation is personal data.
func (s *Store) AuthorizePersonalRecordWrites(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	member syntax.DID,
	token scope.Set,
	writes []spaces.Write,
) error {
	group := space.SpaceAuthority()
	if member == "" || member == group {
		return fmt.Errorf("%w: personal member required", ErrWriteForbidden)
	}
	policy, err := s.spaces.GetSpacePolicy(ctx, space)
	if err != nil {
		return err
	}
	actor, err := s.LoadAccess(ctx, group, member)
	if err != nil {
		return err
	}
	_, writer := actor.PersonalSpaceAccess(space, policy)
	if !writer {
		return fmt.Errorf("%w: member does not have current write access", ErrWriteForbidden)
	}
	writes, err = s.resolvePuts(ctx, space, member, writes)
	if err != nil {
		return err
	}
	for _, write := range writes {
		if !token.AllowsRecord(space, write.Collection, scope.Action(write.Action)) {
			return fmt.Errorf("%w: missing personal write scope", ErrWriteForbidden)
		}
		switch {
		case space == MembersSpace(group) && write.Collection == ConfirmationCollection:
			if write.Rkey != "self" {
				return fmt.Errorf("%w: confirmation must use self", ErrInvalidRecord)
			}
			if write.Action != spaces.WriteDelete {
				var confirmation atgrp_api.OrgAtgrpConfirmation
				if err := decodeWrite(write, &confirmation); err != nil {
					return err
				}
				if _, err := syntax.ParseDatetime(confirmation.CreatedAt); err != nil {
					return fmt.Errorf(
						"%w: invalid confirmation createdAt: %w",
						ErrInvalidRecord,
						err,
					)
				}
			}
		case habitat_syntax.IsAtgrpConfigurationSpaceType(space.SpaceType()):
			return fmt.Errorf(
				"%w: only a confirmation can be written as the member",
				ErrWriteForbidden,
			)
		default:
			if err := checkRecordLocation(space, write.Collection); err != nil {
				return err
			}
		}
	}
	return nil
}

// resolvePuts returns writes with each put replaced by the create or update it
// amounts to against repo's records in space, as the writes before it leave
// them, so that it can be authorized as what it does. A put without an rkey
// is a create, of a record at a generated one.
func (s *Store) resolvePuts(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []spaces.Write,
) ([]spaces.Write, error) {
	resolved := slices.Clone(writes)
	held := make(map[[2]string]bool)
	for i, write := range resolved {
		path := [2]string{write.Collection.String(), write.Rkey.String()}
		if write.Action == spaces.WritePut {
			exists, known := held[path]
			if !known && write.Rkey != "" {
				_, err := s.spaces.GetRecord(ctx, space, repo, write.Collection, write.Rkey)
				if err != nil && !errors.Is(err, spaces.ErrRecordNotFound) &&
					!errors.Is(err, spaces.ErrSpaceNotFound) {
					return nil, fmt.Errorf("resolve put: %w", err)
				}
				exists = err == nil
			}
			resolved[i].Action = spaces.WriteCreate
			if exists {
				resolved[i].Action = spaces.WriteUpdate
			}
		}
		if write.Rkey != "" {
			held[path] = resolved[i].Action != spaces.WriteDelete
		}
	}
	return resolved, nil
}

// ValidateGroupWriteResult checks the proposed state inside the same group
// transaction. This permits a role deletion and removal of its assignments
// in one batch, without allowing an undefined role that could be revived.
func (s *Store) ValidateGroupWriteResult(
	ctx context.Context, group syntax.DID, plan GroupWritePlan,
) error {
	if len(plan.deletedRoles) > 0 {
		if err := s.checkDeletedRoles(ctx, group, plan.deletedRoles); err != nil {
			return err
		}
	}
	if plan.keepAdmin {
		ok, err := s.HasRecoveryMember(ctx, group)
		if err != nil {
			return err
		}
		if !ok {
			return ErrLastAdmin
		}
	}
	return nil
}

// HasRecoveryMember reports whether someone can administer the group, using
// current roles and the members-space policy. Policy updates use it before
// and after the change to avoid removing the last way to recover access.
func (s *Store) HasRecoveryMember(ctx context.Context, group syntax.DID) (bool, error) {
	policy, err := s.spaces.GetSpacePolicy(ctx, MembersSpace(group))
	if err != nil {
		return false, err
	}
	return s.hasRecoveryMember(ctx, group, "", policy)
}

func checkRecordLocation(space habitat_syntax.SpaceURI, collection syntax.NSID) error {
	switch collection {
	case RoleCollection, MembershipCollection, CredentialRolePolicyCollection, "org.atgrp.rule":
		if space == MembersSpace(space.SpaceAuthority()) {
			return nil
		}
	case "org.atgrp.about", "org.atgrp.config":
		if space.SpaceType() == habitat_syntax.AtgrpMetaSpaceType && space.SpaceKey() == "self" {
			return nil
		}
	case "com.atproto.label.record", habitat_syntax.SpacePolicyCollection:
		// Moderation is not enabled, and the host publishes space policy.
	default:
		if !strings.HasPrefix(collection.String(), "org.atgrp.") &&
			!habitat_syntax.IsAtgrpConfigurationSpaceType(space.SpaceType()) {
			return nil
		}
	}
	return fmt.Errorf(
		"%w: protected collection or incorrect space for %s",
		ErrWriteForbidden,
		collection,
	)
}

type recordWriteCheck struct {
	store        *Store
	group        syntax.DID
	space        habitat_syntax.SpaceURI
	policy       spaces.Policy
	actor        Access
	createdRoles map[string]bool
	// policyWrites is the batch's write of each role's credential policy.
	policyWrites map[string]spaces.Write
}

func (c recordWriteCheck) role(ctx context.Context, write spaces.Write) error {
	id := write.Rkey.String()
	if !ValidRoleID(id) {
		return fmt.Errorf("%w: invalid role ID %q", ErrInvalidRecord, id)
	}
	if !c.actor.CanAssignRole(id) {
		return fmt.Errorf("%w: authorizer cannot change role %q", ErrWriteForbidden, id)
	}
	var before atgrp_api.OrgAtgrpRole
	if write.Action != spaces.WriteCreate {
		var err error
		before, err = c.store.getRole(ctx, c.group, id)
		if err != nil {
			return err
		}
	}
	if write.Action == spaces.WriteDelete {
		return nil
	}

	var after atgrp_api.OrgAtgrpRole
	if err := decodeWrite(write, &after); err != nil {
		return err
	}
	if len(after.DisplayName) > 640 || len(after.Description) > 20000 ||
		len(after.CanAssign) > 100 || len(after.Permissions) > 100 {
		return fmt.Errorf("%w: role exceeds size limits", ErrInvalidRecord)
	}
	oldOwn := groupPermissions(c.group, before.Permissions)
	held := c.actor.Permissions
	for _, raw := range after.Permissions {
		if len(raw) > 2000 {
			return fmt.Errorf("%w: role permission exceeds size limit", ErrInvalidRecord)
		}
		if slices.Contains(before.Permissions, raw) && (before.Default || !after.Default) {
			continue
		}
		requested, err := parseGroupScope(c.group, raw)
		if err != nil || len(requested) == 0 {
			return fmt.Errorf("%w: unsupported role permission %q", ErrInvalidRecord, raw)
		}
		for _, want := range requested {
			// Making a role a default delegates it to every invitee, even
			// when its permission strings themselves were not edited.
			heldBefore := (before.Default || !after.Default) && oldOwn.Allows(want)
			if heldBefore || held.Allows(want) {
				continue
			}
			canDelegate, err := c.canDelegatePermission(ctx, want)
			if err != nil {
				return err
			}
			if !canDelegate {
				return fmt.Errorf(
					"%w: role adds a permission the authorizer lacks",
					ErrWriteForbidden,
				)
			}
		}
	}
	for _, role := range after.CanAssign {
		if role != wildcard && !ValidRoleID(role) {
			return fmt.Errorf("%w: invalid canAssign role %q", ErrInvalidRecord, role)
		}
		heldBefore := slices.Contains(before.CanAssign, wildcard) ||
			slices.Contains(before.CanAssign, role)
		if (after.Default && !before.Default || !heldBefore) && !c.actor.CanAssignRole(role) {
			return fmt.Errorf("%w: authorizer cannot delegate role %q", ErrWriteForbidden, role)
		}
	}
	if after.Default && !before.Default {
		if err := c.canDefaultCredentialPolicy(ctx, id); err != nil {
			return err
		}
		return c.canDefaultPolicyGrants(ctx, id)
	}
	return nil
}

// canDefaultCredentialPolicy checks that the authorizer holds every
// credential permission of role id's policy, as this batch leaves it, before
// the role becomes a default and its policy goes to every invitee.
func (c recordWriteCheck) canDefaultCredentialPolicy(ctx context.Context, id string) error {
	var permissions []string
	if write, ok := c.policyWrites[id]; ok {
		if write.Action != spaces.WriteDelete {
			var policy habitat_api.NetworkHabitatCredentialRolePolicy
			if err := decodeWrite(write, &policy); err != nil {
				return err
			}
			permissions = policy.Permissions
		}
	} else if !c.createdRoles[id] {
		// A role created here starts with no policy: an orphan stored under
		// its ID is deleted with the batch.
		var err error
		permissions, err = c.store.storedCredentialPolicy(ctx, c.group, id)
		if err != nil {
			return err
		}
	}
	granted, _ := credentialScopes(c.group, permissions, false)
	for _, want := range granted {
		if !c.actor.Permissions.Allows(want) {
			return fmt.Errorf(
				"%w: default role would grant a credential permission the authorizer lacks",
				ErrWriteForbidden,
			)
		}
	}
	return nil
}

func (c recordWriteCheck) canDelegatePermission(
	ctx context.Context,
	want scope.Scope,
) (bool, error) {
	// A local policy can never cover a wildcard or other group authority.
	s, ok := want.(scope.Space)
	if !ok || s.Type == scope.Any || s.Authority != scope.Selector(c.group.String()) ||
		s.Key == scope.Any {
		return false, nil
	}
	space := habitat_syntax.ConstructSpaceURI(
		c.group,
		syntax.NSID(s.Type),
		habitat_syntax.SpaceKey(s.Key),
	)
	if space == c.space {
		return c.actor.SpacePermissions(space, c.policy).Allows(want), nil
	}
	policy, err := c.store.spaces.GetSpacePolicy(ctx, space)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return c.actor.SpacePermissions(space, policy).Allows(want), nil
}

func (c recordWriteCheck) canDefaultPolicyGrants(ctx context.Context, id string) error {
	return c.store.visitGroupPolicies(
		ctx,
		c.group,
		func(space habitat_syntax.SpaceURI, policy spaces.Policy) error {
			for _, grant := range policy.Grants {
				if grant.Role != id {
					continue
				}
				read, write := c.actor.PersonalSpaceAccess(space, policy)
				if grant.Read && !read || grant.Write && !write {
					return fmt.Errorf(
						"%w: default role would grant personal space access the authorizer lacks",
						ErrWriteForbidden,
					)
				}
				held := c.actor.SpacePermissions(space, policy)
				roleOnly := Access{Member: true, group: c.group, Roles: []string{id}}
				for _, want := range roleOnly.spacePermissions(space, policy) {
					if !held.Allows(want) {
						return fmt.Errorf(
							"%w: default role would grant a space permission the authorizer lacks",
							ErrWriteForbidden,
						)
					}
				}
			}
			return nil
		},
	)
}

// rolePolicy checks a write of a role's credential policy as a write of the
// role itself is checked: the authorizer must be able to assign the role, and
// can add only credential permissions they hold. An entry the policy already
// had, or one narrower than it, may stay, as a role's permissions may.
// Providers are not checked against those this host knows: a policy naming
// another grants nothing, and an app's request for it is refused anyway.
func (c recordWriteCheck) rolePolicy(ctx context.Context, write spaces.Write) error {
	id := write.Rkey.String()
	if !ValidRoleID(id) {
		return fmt.Errorf("%w: invalid role ID %q", ErrInvalidRecord, id)
	}
	if !c.actor.CanAssignRole(id) {
		return fmt.Errorf("%w: authorizer cannot change role %q", ErrWriteForbidden, id)
	}
	if write.Action == spaces.WriteDelete {
		// Even for a role that is gone, to clear away what it left.
		return nil
	}
	if !c.createdRoles[id] {
		_, err := c.store.getRole(ctx, c.group, id)
		if errors.Is(err, spaces.ErrRecordNotFound) {
			return fmt.Errorf("%w: no role %q for the policy", ErrInvalidRecord, id)
		}
		if err != nil {
			return err
		}
	}
	var after habitat_api.NetworkHabitatCredentialRolePolicy
	if err := decodeWrite(write, &after); err != nil {
		return err
	}
	// An absent list is refused, not read as an empty policy, which would
	// revoke every credential of the role.
	if after.Permissions == nil {
		return fmt.Errorf("%w: missing role policy permissions", ErrInvalidRecord)
	}
	if err := validCredentialPermissions(c.group, after.Permissions); err != nil {
		return err
	}
	var before []string
	if write.Action == spaces.WriteUpdate {
		var err error
		before, err = c.store.storedCredentialPolicy(ctx, c.group, id)
		if err != nil {
			return err
		}
	}
	oldScopes, _ := credentialScopes(c.group, before, false)
	old := scope.Set{}.With(oldScopes...)
	for _, raw := range after.Permissions {
		if slices.Contains(before, raw) {
			continue
		}
		requested, err := credentialScopes(c.group, []string{raw}, true)
		if err != nil {
			return err
		}
		for _, want := range requested {
			if !old.Allows(want) && !c.actor.Permissions.Allows(want) {
				return fmt.Errorf(
					"%w: policy adds a permission the authorizer lacks", ErrWriteForbidden)
			}
		}
	}
	return nil
}

// membership checks a write of did's membership. An update changes their
// roles; a delete ejects them, and every role they hold must be one the
// authorizer may assign (atgrp spec, Roles). A membership is only ever
// created by redeeming an invite.
func (c recordWriteCheck) membership(ctx context.Context, write spaces.Write) (syntax.DID, error) {
	if write.Action != spaces.WriteUpdate && write.Action != spaces.WriteDelete {
		return "", fmt.Errorf(
			"%w: a membership is created only by redeeming an invite",
			ErrWriteForbidden,
		)
	}
	did := syntax.DID(write.Rkey)
	before, err := c.store.GetMembership(ctx, c.group, did)
	if err != nil {
		return "", err
	}
	if write.Action == spaces.WriteDelete {
		if !c.actor.CanChangeRoles(before.Roles, nil) {
			return "", fmt.Errorf(
				"%w: authorizer cannot remove a member holding one or more of their roles",
				ErrWriteForbidden,
			)
		}
		return did, nil
	}
	var after atgrp_api.OrgAtgrpMembership
	if err := decodeWrite(write, &after); err != nil {
		return "", err
	}
	if err := validateMembership(after); err != nil {
		return "", err
	}
	if after.CreatedAt != before.CreatedAt {
		return "", fmt.Errorf("%w: membership createdAt cannot change", ErrInvalidRecord)
	}
	if !c.actor.CanChangeRoles(before.Roles, after.Roles) {
		return "", fmt.Errorf(
			"%w: authorizer cannot grant or revoke one or more roles",
			ErrWriteForbidden,
		)
	}
	for _, role := range after.Roles {
		if !c.createdRoles[role] {
			if _, err := c.store.getRole(ctx, c.group, role); err != nil {
				return "", fmt.Errorf("lookup assigned role %q: %w", role, err)
			}
		}
	}
	return did, nil
}

func decodeWrite(write spaces.Write, out any) error {
	value, err := atdata.UnmarshalCBOR(write.Value.CBOR())
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRecord, err)
	}
	return decodeRecord(value, write.Collection.String(), out)
}

func (s *Store) checkDeletedRoles(ctx context.Context, group syntax.DID, deleted []string) error {
	space := MembersSpace(group)
	collection := syntax.NSID(MembershipCollection)
	records, err := s.spaces.ListRecords(ctx, space, group, &collection)
	if err != nil {
		return err
	}
	for _, record := range records {
		membership, err := readMembership(space, &record)
		if err != nil {
			return err
		}
		for _, role := range deleted {
			if slices.Contains(membership.Roles, role) {
				return fmt.Errorf("%w: %q", ErrRoleInUse, role)
			}
		}
	}
	return s.visitGroupPolicies(
		ctx,
		group,
		func(_ habitat_syntax.SpaceURI, policy spaces.Policy) error {
			for _, grant := range policy.Grants {
				if slices.Contains(deleted, grant.Role) {
					return fmt.Errorf("%w: %q", ErrRoleInUse, grant.Role)
				}
			}
			return nil
		},
	)
}

func (s *Store) visitGroupPolicies(
	ctx context.Context,
	group syntax.DID,
	f func(habitat_syntax.SpaceURI, spaces.Policy) error,
) error {
	uris, err := s.spaces.ListSpaces(ctx, group, &group, nil)
	if err != nil {
		return err
	}
	for _, space := range uris {
		policy, err := s.spaces.GetSpacePolicy(ctx, space)
		if errors.Is(err, spaces.ErrSpaceNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if policy.Type == spaces.PolicyAtgrp {
			if err := f(space, policy); err != nil {
				return err
			}
		}
	}
	return nil
}

package atgrp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bradenaw/juniper/xslices"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
)

// The methods Habitat serves for a group, or signs for as a group. A group
// grants them to a role through rpc: permissions, as the spec does for any
// group-scoped method, so who may call each is always decided by roles.
var (
	// MCPConfigureMethods configure the MCP servers a group's members use.
	MCPConfigureMethods = []string{
		"network.habitat.mcp.addServer",
		"network.habitat.mcp.updateServer",
		"network.habitat.mcp.removeServer",
	}
	// ConfigureMethods configure a group's LLM connections, search and
	// credential clients.
	ConfigureMethods = []string{
		"network.habitat.credential.listClients",
		"network.habitat.credential.deleteClient",
		"network.habitat.llm.addConnection",
		"network.habitat.llm.updateConnection",
		"network.habitat.llm.removeConnection",
		"network.habitat.search.listCollections",
		"network.habitat.search.addCollection",
		"network.habitat.search.removeCollection",
	}
	// MemberMethods use what a group has configured: its credential
	// connections, MCP servers, LLM connections and search.
	MemberMethods = []string{
		"network.habitat.credential.disconnect",
		"network.habitat.credential.listConnections",
		"network.habitat.credential.listProviders",
		"network.habitat.credential.setShared",
		"network.habitat.llm.listConnections",
		"network.habitat.mcp.debug",
		"network.habitat.mcp.disconnectServer",
		"network.habitat.mcp.listServers",
		"network.habitat.mcp.search",
		"network.habitat.mcp.startAuthorization",
	}
	// RelationshipMethods are the relationship methods, which a group's
	// session calls as the group, to share the group's docs for one.
	RelationshipMethods = []string{
		"network.habitat.relationship.checkSpaceRelation",
		"network.habitat.relationship.checkUserRelation",
		"network.habitat.relationship.deleteRelation",
		"network.habitat.relationship.listRelatedSpaces",
		"network.habitat.relationship.listRelations",
		"network.habitat.relationship.resolveRelations",
		"network.habitat.relationship.resolveSpaces",
		"network.habitat.relationship.setSpaceRelation",
		"network.habitat.relationship.setUserRelation",
	}
)

// configurePermission grants the methods that configure a group.
func configurePermission() string {
	return RPCPermission(slices.Concat(ConfigureMethods, MCPConfigureMethods)...)
}

// memberPermission grants the methods every member of a group may call.
func memberPermission() string {
	return RPCPermission(slices.Concat(MemberMethods, RelationshipMethods)...)
}

// GrantBuiltinMethods adds to group's admin and member roles the rpc:
// permissions those roles are created with, where a role still exists and
// lacks one. Groups made before a method was granted by role get it this
// way; a group that has it already is left as it is. It also gives the admin
// role its credential policy, where the role has none.
func (s *Store) GrantBuiltinMethods(ctx context.Context, group syntax.DID) error {
	return s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		store := s.WithTx(tx)
		for _, builtin := range []struct {
			id          string
			permissions []string
		}{
			{AdminRole, []string{configurePermission(), memberPermission()}},
			{MemberRole, []string{memberPermission()}},
		} {
			id, permissions := builtin.id, builtin.permissions
			role, err := store.getRole(ctx, group, id)
			if errors.Is(err, spaces.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return fmt.Errorf("get %s role of %s: %w", id, group, err)
			}
			missing := slices.DeleteFunc(slices.Clone(permissions), func(permission string) bool {
				return slices.Contains(role.Permissions, permission)
			})
			if id == AdminRole {
				if err := store.grantAdminCredentialPolicy(ctx, group); err != nil {
					return err
				}
			}
			if len(missing) == 0 {
				continue
			}
			role.Permissions = append(role.Permissions, missing...)
			value, err := spaces.MarshalRecord(role)
			if err != nil {
				return err
			}
			if _, _, err := store.spaces.PutRecord(
				ctx, MembersSpace(group), group, RoleCollection, syntax.RecordKey(id), value,
			); err != nil {
				return fmt.Errorf("grant methods to the %s role of %s: %w", id, group, err)
			}
		}
		return nil
	})
}

// GrantMemberMethod adds method to group's member role if the role still holds
// every one of held, the methods it was created with before method existed. A
// role that a group took one of them from is left as it is, as is one that
// grants method already.
func (s *Store) GrantMemberMethod(
	ctx context.Context, group syntax.DID, method string, held []string,
) error {
	return s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		store := s.WithTx(tx)
		role, err := store.getRole(ctx, group, MemberRole)
		if errors.Is(err, spaces.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get member role of %s: %w", group, err)
		}
		permissions := groupPermissions(group, role.Permissions)
		allows := func(method string) bool {
			return permissions.Allows(scope.RPC{Method: scope.Selector(method), Aud: scope.Any})
		}
		if allows(method) || !xslices.All(held, allows) {
			return nil
		}
		role.Permissions = append(role.Permissions, RPCPermission(method))
		value, err := spaces.MarshalRecord(role)
		if err != nil {
			return err
		}
		if _, _, err := store.spaces.PutRecord(
			ctx, MembersSpace(group), group, RoleCollection, MemberRole, value,
		); err != nil {
			return fmt.Errorf("grant %s to the member role of %s: %w", method, group, err)
		}
		return nil
	})
}

// grantAdminCredentialPolicy writes the admin role's credential policy unless
// the role has one already, even an empty one a group chose.
func (s *Store) grantAdminCredentialPolicy(ctx context.Context, group syntax.DID) error {
	_, err := s.spaces.GetRecord(
		ctx, MembersSpace(group), group, CredentialRolePolicyCollection, AdminRole)
	if err == nil {
		return nil
	}
	if !errors.Is(err, spaces.ErrRecordNotFound) {
		return fmt.Errorf("get credential policy of %s: %w", group, err)
	}
	value, err := newCredentialRolePolicy([]string{AdminCredentialPolicy})
	if err != nil {
		return err
	}
	if _, _, err := s.spaces.PutRecord(
		ctx, MembersSpace(group), group, CredentialRolePolicyCollection, AdminRole, value,
	); err != nil {
		return fmt.Errorf("grant credential policy to the admin role of %s: %w", group, err)
	}
	return nil
}

// RPCPermission is the rpc: permission granting methods at any audience.
func RPCPermission(methods ...string) string {
	query := url.Values{"lxm": methods, "aud": {string(scope.Any)}}
	return "rpc?" + query.Encode()
}

// AllowsMethod reports whether actor's roles in group grant the rpc:
// permission for method. The group account itself holds every permission.
func (s *Store) AllowsMethod(
	ctx context.Context, group, actor syntax.DID, method syntax.NSID,
) (bool, error) {
	access, err := s.LoadAccess(ctx, group, actor)
	if err != nil {
		return false, err
	}
	if !access.Member {
		return false, nil
	}
	return access.Permissions.Allows(scope.RPC{Method: scope.Selector(method), Aud: scope.Any}), nil
}

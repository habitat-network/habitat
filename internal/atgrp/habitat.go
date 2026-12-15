package atgrp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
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
	// ConfigureMethods configure a group's LLM connections and search.
	ConfigureMethods = []string{
		"network.habitat.llm.addConnection",
		"network.habitat.llm.updateConnection",
		"network.habitat.llm.removeConnection",
		"network.habitat.search.listCollections",
		"network.habitat.search.addCollection",
		"network.habitat.search.removeCollection",
	}
	// BridgeLinkMethods link a member's accounts at a group's bridge
	// connections' sources.
	BridgeLinkMethods = []string{
		"network.habitat.bridge.listAccountLinks",
		"network.habitat.bridge.startAccountLink",
		"network.habitat.bridge.unlinkAccount",
	}
	// BridgeDiscoveryMethods find the bridged spaces a member can read.
	BridgeDiscoveryMethods = []string{
		"network.habitat.bridge.listSpaces",
	}
	// MemberMethods use what a group has configured: its MCP servers, LLM
	// connections, search and bridge connections.
	MemberMethods = append(slices.Concat(BridgeLinkMethods, BridgeDiscoveryMethods),
		"network.habitat.llm.listConnections",
		"network.habitat.mcp.debug",
		"network.habitat.mcp.disconnectServer",
		"network.habitat.mcp.listServers",
		"network.habitat.mcp.search",
		"network.habitat.mcp.startAuthorization",
	)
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
// way; a group that has it already is left as it is.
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

// GrantMethods adds to group's admin and member roles, where a role still
// exists, one rpc: permission for those of methods the role does not allow
// already. Methods are checked one by one, so a permission an admin took
// away from a role is never given back with a new method, and a second call
// changes nothing.
func (s *Store) GrantMethods(ctx context.Context, group syntax.DID, methods []string) error {
	return s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		store := s.WithTx(tx)
		for _, id := range []string{AdminRole, MemberRole} {
			role, err := store.getRole(ctx, group, id)
			if errors.Is(err, spaces.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return fmt.Errorf("get %s role of %s: %w", id, group, err)
			}
			held := groupPermissions(group, role.Permissions)
			missing := slices.DeleteFunc(slices.Clone(methods), func(method string) bool {
				return held.Allows(scope.RPC{Method: scope.Selector(method), Aud: scope.Any})
			})
			if len(missing) == 0 {
				continue
			}
			role.Permissions = append(role.Permissions, RPCPermission(missing...))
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

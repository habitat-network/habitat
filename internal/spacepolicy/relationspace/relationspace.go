// Package relationspace implements network.habitat.relationspace.policy,
// Habitat's own policy: access is decided by the space's
// network.habitat.relationship.userRelation and spaceRelation records, which
// the perms store keeps in OpenFGA.
package relationspace

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Type is the policy object's $type.
const Type syntax.NSID = "network.habitat.relationspace.policy"

// RoleChecker resolves relationship roles. [perms.Store] implements it.
type RoleChecker interface {
	// ListUserSubjects lists the users holding role on space, flattening
	// spaceRelations.
	ListUserSubjects(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) ([]syntax.DID, error)
	CheckUserHasSpaceRole(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) (bool, error)
}

// roleFor maps each action onto the relationship role that grants it.
var roleFor = map[spacepolicy.Action]habitat_syntax.SpaceRole{
	spacepolicy.ActionRead:  habitat_syntax.SpaceRoleReader,
	spacepolicy.ActionWrite: habitat_syntax.SpaceRoleWriter,
	// Managing the space itself (updateSpace, deleteSpace, removeWriter) has
	// always been the owner's. Managers administer relationships, through
	// relationspace's own methods, which check that role directly.
	spacepolicy.ActionManage: habitat_syntax.SpaceRoleOwner,
}

// Policy is the relationspace [spacepolicy.Policy].
type Policy struct {
	spacepolicy.NoHooks
	roles RoleChecker
}

// New returns the relationspace policy, which resolves roles with roles.
func New(roles RoleChecker) Policy { return Policy{roles: roles} }

// Type implements [spacepolicy.Policy].
func (Policy) Type() syntax.NSID { return Type }

// Parse implements [spacepolicy.Policy]. relationspace has no configuration.
func (p Policy) Parse(json.RawMessage) (spacepolicy.Config, error) {
	return Config{roles: p.roles}, nil
}

// Config is a relationspace policy object. It has no fields.
type Config struct {
	Lexicon habitat.RelationspacePolicy
	roles   RoleChecker
}

// Type implements [spacepolicy.Config].
func (Config) Type() syntax.NSID { return Type }

// MarshalJSON implements [spacepolicy.Config].
func (c Config) MarshalJSON() ([]byte, error) {
	lexicon := c.Lexicon
	lexicon.LexiconTypeID = Type.String()
	return json.Marshal(lexicon)
}

// Check implements [spacepolicy.Config]: read needs the reader role, write
// the writer role and manage the owner role (each implied by the ones above
// it). An anonymous actor has no roles.
func (c Config) Check(ctx context.Context, req spacepolicy.Request) (spacepolicy.Decision, error) {
	did, ok := req.Actor.Account()
	role, known := roleFor[req.Action]
	if !ok || !known {
		return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
	}
	allowed, err := c.roles.CheckUserHasSpaceRole(ctx, did, req.Space, role)
	if err != nil {
		return spacepolicy.Decision{}, fmt.Errorf("check space role: %w", err)
	}
	if !allowed {
		return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
	}
	return spacepolicy.Allow(), nil
}

// Readers implements [spacepolicy.Config]: the users holding the reader role.
func (c Config) Readers(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) (spacepolicy.Audience, error) {
	users, err := c.roles.ListUserSubjects(ctx, space, habitat_syntax.SpaceRoleReader)
	if err != nil {
		return spacepolicy.Audience{}, fmt.Errorf("list readers: %w", err)
	}
	return spacepolicy.Audience{Users: users}, nil
}

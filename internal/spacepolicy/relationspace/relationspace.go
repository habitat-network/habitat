// Package relationspace implements network.habitat.relationspace.policy,
// Habitat's own policy: access is decided by the
// network.habitat.relationship.userRelation and spaceRelation records in the
// repo of the space's authority.
package relationspace

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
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
	roles   RoleChecker
	records *spaces.Store
}

// New returns the relationspace policy, which resolves roles with roles and
// reads relation records from records.
func New(roles RoleChecker, records *spaces.Store) Policy {
	return Policy{roles: roles, records: records}
}

// Type implements [spacepolicy.Policy].
func (Policy) Type() syntax.NSID { return Type }

// WithTx implements [spacepolicy.Policy]: relation records are read through
// tx.
func (p Policy) WithTx(tx *gorm.DB) spacepolicy.Policy {
	return Policy{roles: p.roles, records: p.records.WithTx(tx)}
}

// Parse implements [spacepolicy.Policy]. relationspace has no configuration.
func (p Policy) Parse(json.RawMessage) (spacepolicy.Config, error) {
	return Config{roles: p.roles, records: p.records}, nil
}

// Config is a relationspace policy object. It has no fields.
type Config struct {
	Lexicon habitat.NetworkHabitatRelationspacePolicyMain
	roles   RoleChecker
	records *spaces.Store
}

// Type implements [spacepolicy.Config].
func (Config) Type() syntax.NSID { return Type }

// MarshalJSON implements [spacepolicy.Config].
func (c Config) MarshalJSON() ([]byte, error) { return json.Marshal(c.Lexicon) }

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

// relationCollections are where relation records live, in the authority's
// repo of the space they govern.
var relationCollections = []syntax.NSID{
	habitat_syntax.UserRelationCollection, habitat_syntax.SpaceRelationCollection,
}

// Grants implements [spacepolicy.Config]: one grant per valid relation record
// in the repo of the space's authority. Records anywhere else, and records
// that aren't valid relations, grant nothing.
func (c Config) Grants(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) ([]spacepolicy.Grant, error) {
	var grants []spacepolicy.Grant
	for _, collection := range relationCollections {
		records, err := c.records.ListRecords(ctx, space, space.SpaceAuthority(), &collection)
		if err != nil {
			return nil, fmt.Errorf("list %s records: %w", collection, err)
		}
		for _, r := range records {
			if grant, ok := ParseRelation(collection, r.Value); ok {
				grants = append(grants, grant)
			}
		}
	}
	return grants, nil
}

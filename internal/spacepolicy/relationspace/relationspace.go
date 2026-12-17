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

// AccessChecker answers what a user holds on a space. [access.Queries]
// implements it.
type AccessChecker interface {
	Check(
		ctx context.Context,
		user syntax.DID,
		a habitat_syntax.Access,
		space habitat_syntax.SpaceURI,
	) (bool, error)
	CheckWrite(ctx context.Context, user syntax.DID, space habitat_syntax.SpaceURI) (bool, error)
}

// Policy is the relationspace [spacepolicy.Policy]. It also writes the
// relation records it reads.
type Policy struct {
	spacepolicy.NoHooks
	access  func(tx *gorm.DB) AccessChecker
	tx      *gorm.DB
	records *spaces.Store
}

// New returns the relationspace policy, which checks access with
// access(tx), tx being the transaction it works in or nil outside one, and
// reads and writes relation records in records.
func New(access func(tx *gorm.DB) AccessChecker, records *spaces.Store) Policy {
	return Policy{access: access, records: records}
}

// Type implements [spacepolicy.Policy].
func (Policy) Type() syntax.NSID { return Type }

// WithTx implements [spacepolicy.Policy]: relation records are read through
// tx.
func (p Policy) WithTx(tx *gorm.DB) spacepolicy.Policy {
	return Policy{access: p.access, tx: tx, records: p.records.WithTx(tx)}
}

// Parse implements [spacepolicy.Policy]. relationspace has no configuration.
func (p Policy) Parse(json.RawMessage) (spacepolicy.Config, error) {
	return Config{access: p.access, tx: p.tx, records: p.records}, nil
}

// Config is a relationspace policy object. It has no fields.
type Config struct {
	Lexicon habitat.NetworkHabitatRelationspacePolicyMain
	// access is called only by Check, so projecting grants needs no checker.
	access  func(tx *gorm.DB) AccessChecker
	tx      *gorm.DB
	records *spaces.Store
}

// Type implements [spacepolicy.Config].
func (Config) Type() syntax.NSID { return Type }

// MarshalJSON implements [spacepolicy.Config].
func (c Config) MarshalJSON() ([]byte, error) { return json.Marshal(c.Lexicon) }

// Check implements [spacepolicy.Config]: read needs read, write any write
// access, and managing the space manage:update. An anonymous actor holds
// nothing.
func (c Config) Check(ctx context.Context, req spacepolicy.Request) (spacepolicy.Decision, error) {
	did, ok := req.Actor.Account()
	if !ok {
		return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
	}
	var allowed bool
	var err error
	checker := c.access(c.tx)
	switch req.Action {
	case spacepolicy.ActionRead:
		allowed, err = checker.Check(ctx, did, habitat_syntax.AccessRead, req.Space)
	case spacepolicy.ActionWrite:
		allowed, err = checker.CheckWrite(ctx, did, req.Space)
	case spacepolicy.ActionManage:
		allowed, err = checker.Check(ctx, did, habitat_syntax.AccessManageUpdate, req.Space)
	}
	if err != nil {
		return spacepolicy.Decision{}, fmt.Errorf("check access: %w", err)
	}
	if !allowed {
		return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
	}
	return spacepolicy.Allow(), nil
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

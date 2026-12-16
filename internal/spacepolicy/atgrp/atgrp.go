// Package atgrp implements org.atgrp.policy, the Atmosphere Groups space
// policy: each of the group's roles is granted read and write access to the
// space, and a member's access is the union of their roles' grants
// (external/atgrp-spec/spec.md, "Roles & access").
package atgrp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Type is the policy object's $type.
const Type syntax.NSID = "org.atgrp.policy"

const (
	maxGrants           = 100
	maxPermissions      = 100
	maxPermissionLength = 2000
)

// RoleID is a role record's key.
type RoleID string

// Roles resolves group membership.
type Roles interface {
	// MemberRoles returns the roles member holds in group: those of a
	// membership the member has confirmed, plus the group's default roles.
	// A non-member holds none.
	MemberRoles(ctx context.Context, group, member syntax.DID) ([]RoleID, error)
}

// Policy is the org.atgrp.policy [spacepolicy.Policy].
type Policy struct {
	spacepolicy.NoHooks
	roles Roles
}

// New returns the org.atgrp.policy policy, which resolves roles with roles.
func New(roles Roles) Policy { return Policy{roles: roles} }

// Type implements [spacepolicy.Policy].
func (Policy) Type() syntax.NSID { return Type }

// WithTx implements [spacepolicy.Policy]. The policy's grants come from the
// policy object alone; who holds each role is resolved elsewhere.
func (p Policy) WithTx(*gorm.DB) spacepolicy.Policy { return p }

// Parse implements [spacepolicy.Policy], validating the org.atgrp.policy
// lexicon's limits: grants is required, has at most 100 entries and one per
// role, roles are record keys, and each grant has at most 100 permissions of
// 1 to 2000 characters.
func (p Policy) Parse(raw json.RawMessage) (spacepolicy.Config, error) {
	var lexicon atgrp_api.OrgAtgrpPolicyMain
	if err := json.Unmarshal(raw, &lexicon); err != nil {
		return nil, fmt.Errorf("%w: %w", spacepolicy.ErrInvalidPolicy, err)
	}
	if lexicon.Grants == nil || len(lexicon.Grants) > maxGrants {
		return nil, fmt.Errorf(
			"%w: grants must be an array with at most %d entries",
			spacepolicy.ErrInvalidPolicy, maxGrants,
		)
	}
	seen := make(map[string]bool, len(lexicon.Grants))
	for _, grant := range lexicon.Grants {
		if _, err := syntax.ParseRecordKey(grant.Role); err != nil {
			return nil, fmt.Errorf("%w: invalid grant role: %w", spacepolicy.ErrInvalidPolicy, err)
		}
		if seen[grant.Role] {
			return nil, fmt.Errorf(
				"%w: duplicate grant for role %q", spacepolicy.ErrInvalidPolicy, grant.Role,
			)
		}
		seen[grant.Role] = true
		if len(grant.Permissions) > maxPermissions {
			return nil, fmt.Errorf(
				"%w: grant has more than %d permissions",
				spacepolicy.ErrInvalidPolicy,
				maxPermissions,
			)
		}
		for _, permission := range grant.Permissions {
			if permission == "" || len(permission) > maxPermissionLength {
				return nil, fmt.Errorf(
					"%w: invalid grant permission length", spacepolicy.ErrInvalidPolicy,
				)
			}
		}
	}
	return Config{Lexicon: lexicon, roles: p.roles}, nil
}

// Config is a parsed org.atgrp.policy object.
type Config struct {
	Lexicon atgrp_api.OrgAtgrpPolicyMain
	roles   Roles
}

// Type implements [spacepolicy.Config].
func (Config) Type() syntax.NSID { return Type }

// MarshalJSON implements [spacepolicy.Config]. grants is always present.
func (c Config) MarshalJSON() ([]byte, error) {
	lexicon := c.Lexicon
	if lexicon.Grants == nil {
		lexicon.Grants = []atgrp_api.OrgAtgrpPolicyGrant{}
	}
	return json.Marshal(lexicon)
}

// Check implements [spacepolicy.Config]. Read is allowed for anyone under
// publicRead, and otherwise for members holding a role with read. Write needs
// a role with write: publicRead doesn't let non-members' records in. Managing
// the space is done as the group account, which is the space's authority, so
// no member manages it directly.
func (c Config) Check(ctx context.Context, req spacepolicy.Request) (spacepolicy.Decision, error) {
	if req.Action == spacepolicy.ActionRead && c.Lexicon.PublicRead {
		return spacepolicy.Allow(), nil
	}
	did, ok := req.Actor.Account()
	if !ok || req.Action == spacepolicy.ActionManage {
		return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
	}
	held, err := c.roles.MemberRoles(ctx, req.Space.SpaceAuthority(), did)
	if err != nil {
		return spacepolicy.Decision{}, fmt.Errorf("get member roles: %w", err)
	}
	if c.grants(held, req.Action) {
		return spacepolicy.Allow(), nil
	}
	return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
}

// grants reports whether any of held is granted action.
func (c Config) grants(held []RoleID, action spacepolicy.Action) bool {
	holds := make(map[RoleID]bool, len(held))
	for _, role := range held {
		holds[role] = true
	}
	for _, grant := range c.Lexicon.Grants {
		if !holds[RoleID(grant.Role)] {
			continue
		}
		if (action == spacepolicy.ActionRead && grant.Read) ||
			(action == spacepolicy.ActionWrite && grant.Write) {
			return true
		}
	}
	return false
}

// Readers implements [spacepolicy.Config]: anyone under publicRead, and the
// holders of each role granted read.
func (c Config) Readers(
	context.Context,
	habitat_syntax.SpaceURI,
) (spacepolicy.Audience, error) {
	audience := spacepolicy.Audience{Public: c.Lexicon.PublicRead}
	for _, grant := range c.Lexicon.Grants {
		if grant.Read {
			audience.Roles = append(audience.Roles, grant.Role)
		}
	}
	return audience, nil
}

// Grants implements [spacepolicy.Config]: each role granted read or write
// access, as a role of the group that is the space's authority, and anyone
// under publicRead.
func (c Config) Grants(
	_ context.Context,
	space habitat_syntax.SpaceURI,
) ([]spacepolicy.Grant, error) {
	var grants []spacepolicy.Grant
	for _, grant := range c.Lexicon.Grants {
		var access []habitat_syntax.Access
		if grant.Read {
			access = append(access, habitat_syntax.AccessRead)
		}
		if grant.Write {
			access = append(access, habitat_syntax.WriteAccess...)
		}
		if len(access) == 0 {
			continue
		}
		grants = append(grants, spacepolicy.Grant{
			Subject: spacepolicy.RoleSubject{Group: space.SpaceAuthority(), Role: grant.Role},
			Access:  access,
		})
	}
	if c.Lexicon.PublicRead {
		grants = append(grants, spacepolicy.Grant{
			Subject: spacepolicy.PublicSubject{},
			Access:  []habitat_syntax.Access{habitat_syntax.AccessRead},
		})
	}
	return grants, nil
}

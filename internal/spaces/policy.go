package spaces

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/api/comatproto"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// The baseline space policies every host of the permissioned-data proposal
// (0016) must support, identified by the $type of the policy object.
const (
	PolicyPersonalSpace = "com.atproto.personalspace.policy"
	PolicyMemberSpace   = "com.atproto.memberspace.policy"
	PolicyManagedSpace  = "com.atproto.managedspace.policy"
)

// PolicyRelationSpace is habitat's own policy: access is decided by the
// space's userRelation and spaceRelation records (the perms store) rather than
// a memberspace member list. It carries no configuration.
const PolicyRelationSpace = "network.habitat.relationspace.policy"

// PolicyAtgrp is the Atmosphere Groups policy. It does not inherit grants
// from the baseline policies or from Habitat space relationships.
const PolicyAtgrp = "org.atgrp.policy"

var (
	// ErrUnsupportedPolicy is returned for a policy this host doesn't
	// implement .
	ErrUnsupportedPolicy = errors.New("unsupported space policy")
	// ErrInvalidPolicy is returned for a malformed policy object.
	ErrInvalidPolicy = errors.New("invalid space policy")
	// ErrReservedSpace is returned if a generic lifecycle operation targets a
	// reserved group configuration space.
	ErrReservedSpace = errors.New("group configuration space is reserved")
)

// Policy is a space's policy: the full configuration of how access to the
// space is decided. Type selects which configuration fields apply.
type Policy struct {
	Type           string   `json:"$type"`
	PublicRead     bool     `json:"publicRead,omitempty"`
	PublicWrite    bool     `json:"publicWrite,omitempty"`
	AllowedApps    []string `json:"allowedApps,omitempty"`
	PublishPolicy  bool     `json:"publishPolicy,omitempty"`
	PublishMembers bool     `json:"publishMembers,omitempty"`
	// ManagingApp is the managedspace policy's did#serviceId reference.
	ManagingApp string       `json:"managingApp,omitempty"`
	Unlisted    bool         `json:"unlisted,omitempty"`
	Grants      []AtgrpGrant `json:"-"`
}

// AtgrpGrant describes one role's personal access and group-account
// permissions in a single space.
type AtgrpGrant struct {
	Role        string   `json:"role"`
	Read        bool     `json:"read,omitempty"`
	Write       bool     `json:"write,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
}

type atgrpPolicyJSON struct {
	Type       string       `json:"$type"`
	PublicRead bool         `json:"publicRead,omitempty"`
	Unlisted   bool         `json:"unlisted,omitempty"`
	Grants     []AtgrpGrant `json:"grants"`
}

func (p Policy) MarshalJSON() ([]byte, error) {
	if p.Type == PolicyAtgrp {
		grants := p.Grants
		if grants == nil {
			grants = []AtgrpGrant{}
		}
		return json.Marshal(atgrpPolicyJSON{
			Type: p.Type, PublicRead: p.PublicRead, Unlisted: p.Unlisted, Grants: grants,
		})
	}
	type alias Policy
	return json.Marshal(alias(p))
}

// ParsePolicy decodes and validates a policy object. Every space has a
// policy, so an empty one is [ErrInvalidPolicy].
func ParsePolicy(raw json.RawMessage) (Policy, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return Policy{}, fmt.Errorf("%w: missing policy", ErrInvalidPolicy)
	}
	var p Policy
	if err := json.Unmarshal(raw, &p); err != nil {
		return Policy{}, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	switch p.Type {
	case PolicyPersonalSpace:
		// No configuration: drop anything extra the caller sent.
		return Policy{Type: PolicyPersonalSpace}, nil
	case PolicyRelationSpace:
		return Policy{Type: PolicyRelationSpace}, nil
	case PolicyMemberSpace:
		p.Unlisted = false
		return p, nil
	case PolicyAtgrp:
		var group atgrpPolicyJSON
		if err := json.Unmarshal(raw, &group); err != nil {
			return Policy{}, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
		}
		if group.Grants == nil || len(group.Grants) > 100 {
			return Policy{}, fmt.Errorf(
				"%w: grants must be an array with at most 100 entries",
				ErrInvalidPolicy,
			)
		}
		seen := make(map[string]bool, len(group.Grants))
		for _, grant := range group.Grants {
			if _, err := syntax.ParseRecordKey(grant.Role); err != nil {
				return Policy{}, fmt.Errorf("%w: invalid grant role: %w", ErrInvalidPolicy, err)
			}
			if seen[grant.Role] {
				return Policy{}, fmt.Errorf(
					"%w: duplicate grant for role %q",
					ErrInvalidPolicy,
					grant.Role,
				)
			}
			seen[grant.Role] = true
			if len(grant.Permissions) > 100 {
				return Policy{}, fmt.Errorf(
					"%w: grant has more than 100 permissions",
					ErrInvalidPolicy,
				)
			}
			for _, permission := range grant.Permissions {
				if permission == "" || len(permission) > 2000 {
					return Policy{}, fmt.Errorf(
						"%w: invalid grant permission length",
						ErrInvalidPolicy,
					)
				}
			}
		}
		return Policy{
			Type:       group.Type,
			PublicRead: group.PublicRead,
			Unlisted:   group.Unlisted,
			Grants:     group.Grants,
		}, nil
	case PolicyManagedSpace:
		did, service, ok := strings.Cut(p.ManagingApp, "#")
		if _, err := syntax.ParseDID(did); !ok || err != nil || service == "" {
			return Policy{}, fmt.Errorf(
				"%w: managingApp must be a did#serviceId reference", ErrInvalidPolicy)
		}
		return Policy{
			Type: PolicyManagedSpace, ManagingApp: p.ManagingApp, PublishPolicy: p.PublishPolicy,
		}, nil
	case "":
		return Policy{}, fmt.Errorf("%w: missing $type", ErrInvalidPolicy)
	default:
		return Policy{}, fmt.Errorf("%w: %s", ErrUnsupportedPolicy, p.Type)
	}
}

// GetSpacePolicy returns the space's policy, or [ErrSpaceNotFound].
func (s *Store) GetSpacePolicy(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
) (Policy, error) {
	return s.getSpacePolicy(ctx, uri, false)
}

// GetRawSpacePolicy returns the space's stored policy object unparsed,
// which is empty for a space stored without one, or ErrSpaceNotFound.
func (s *Store) GetRawSpacePolicy(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
) (json.RawMessage, error) {
	var row space
	err := s.spacePolicyRow(ctx, uri).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrSpaceNotFound
	} else if err != nil {
		return nil, err
	}
	return json.RawMessage(row.Policy), nil
}

func (s *Store) getSpacePolicy(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	lock bool,
) (Policy, error) {
	var row space
	query := s.spacePolicyRow(ctx, uri)
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err := query.First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Policy{}, ErrSpaceNotFound
	} else if err != nil {
		return Policy{}, err
	}
	return ParsePolicy(json.RawMessage(row.Policy))
}

// SetSpacePolicy replaces a non-group space's policy wholesale, or returns
// ErrSpaceNotFound. A group policy, or a space that has one, returns
// ErrUnsupportedPolicy: see [SetGroupSpacePolicy].
func (s *Store) SetSpacePolicy(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	policy Policy,
) error {
	if policy.Type == PolicyAtgrp || habitat_syntax.IsAtgrpConfigurationSpaceType(uri.SpaceType()) {
		return fmt.Errorf("%w: group policy requires group space management", ErrUnsupportedPolicy)
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		group := s.WithTx(tx)
		current, err := group.getSpacePolicy(ctx, uri, true)
		if err != nil {
			return err
		}
		if current.Type == PolicyAtgrp {
			return fmt.Errorf(
				"%w: group policy requires group space management",
				ErrUnsupportedPolicy,
			)
		}
		return group.saveSpacePolicy(ctx, uri, policy)
	})
}

// SetGroupSpacePolicy stores and publishes the canonical policy in the same
// transaction. This is a trusted primitive for provisioning and group space
// management. The caller must already have authorized the change, and can
// pass a transaction-bound store to include it in a larger operation.
func SetGroupSpacePolicy(
	ctx context.Context,
	store *Store,
	uri habitat_syntax.SpaceURI,
	policy Policy,
) error {
	return store.setGroupSpacePolicy(ctx, uri, policy)
}

func (s *Store) setGroupSpacePolicy(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	policy Policy,
) error {
	if policy.Type != PolicyAtgrp {
		return fmt.Errorf("%w: expected a group policy", ErrUnsupportedPolicy)
	}
	if habitat_syntax.IsAtgrpConfigurationSpaceType(uri.SpaceType()) {
		if uri.SpaceKey() != "self" {
			return ErrReservedSpace
		}
		policy.Unlisted = false
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	policy, err = ParsePolicy(raw)
	if err != nil {
		return err
	}
	value, err := MarshalRecord(comatproto.ComAtprotoSpacePolicy{Policy: policy})
	if err != nil {
		return fmt.Errorf("marshal group policy record: %w", err)
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		group := s.WithTx(tx)
		// Lock the authority's repo before the space row, in the same order
		// as PutRecord, to keep the record and private policy in step.
		if err := lockRepo(tx, uri, uri.SpaceAuthority()); err != nil {
			return err
		}
		if err := group.saveSpacePolicy(ctx, uri, policy); err != nil {
			return err
		}
		_, _, err := group.PutRecord(
			ctx,
			uri,
			uri.SpaceAuthority(),
			habitat_syntax.SpacePolicyCollection,
			"self",
			value,
		)
		return err
	})
}

// ReplaceBridgeSpacePolicy replaces the policy of a bridged space (a type
// under [habitat_syntax.BridgeSpaceTypePrefix]) with policy, whatever kind
// either is; any other space is [ErrUnsupportedPolicy]. A group policy is
// stored unlisted, since bridged spaces stay off the group's space index, and
// published as [SetGroupSpacePolicy] does. Any other policy is only saved:
// publishing it, and unpublishing the policy it replaces, is the policy
// hooks' work (spacepolicy.Lifecycle.ReplaceBridgeKind).
//
// It is a trusted primitive for the bridge host, which has already revoked
// what the old kind granted; it neither revokes nor runs hooks. Pass a
// transaction-bound store to include it in a larger operation.
func ReplaceBridgeSpacePolicy(
	ctx context.Context,
	store *Store,
	uri habitat_syntax.SpaceURI,
	policy Policy,
) error {
	if !habitat_syntax.IsBridgeSpaceType(uri.SpaceType()) {
		return fmt.Errorf("%w: %s is not a bridged space", ErrUnsupportedPolicy, uri)
	}
	if policy.Type == PolicyAtgrp {
		policy.Unlisted = true
		return store.setGroupSpacePolicy(ctx, uri, policy)
	}
	raw, err := encodeSpacePolicy(policy)
	if err != nil {
		return err
	}
	canonical, err := ParsePolicy(raw)
	if err != nil {
		return err
	}
	return store.saveSpacePolicy(ctx, uri, canonical)
}

// encodeSpacePolicy validates a non-group policy for a new space and returns
// its canonical encoding.
func encodeSpacePolicy(policy Policy) ([]byte, error) {
	if policy.Type == PolicyAtgrp {
		return nil, fmt.Errorf(
			"%w: group policy requires group space management", ErrUnsupportedPolicy,
		)
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		return nil, err
	}
	policy, err = ParsePolicy(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(policy)
}

func (s *Store) saveSpacePolicy(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	policy Policy,
) error {
	raw, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	res := s.spacePolicyRow(ctx, uri).Update("policy", raw)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrSpaceNotFound
	}
	return nil
}

func (s *Store) spacePolicyRow(ctx context.Context, uri habitat_syntax.SpaceURI) *gorm.DB {
	return s.db.WithContext(ctx).
		Scopes(spaceWhere(uri)).
		Model(&space{})
}

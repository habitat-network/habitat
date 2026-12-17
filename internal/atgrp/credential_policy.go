package atgrp

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// CredentialRolePolicyCollection holds the credential: permissions of each
// role, one record per role under the role's ID.
const CredentialRolePolicyCollection = habitat_syntax.CredentialRolePolicyCollection

// AdminCredentialPolicy is the credential permission of a group's admin role:
// every action on every provider's credentials.
const AdminCredentialPolicy = "credential:*?action=proxy&action=token&action=verify&action=manage"

// ErrNotCredentialPermission is returned for a role policy entry that is not a
// credential: scope.
var ErrNotCredentialPermission = errors.New("atgrp: not a credential permission")

const (
	maxPolicyPermissions   = 100
	maxPolicyPermissionLen = 2000
)

// newCredentialRolePolicy marshals a role policy record.
func newCredentialRolePolicy(permissions []string) (spaces.MarshaledRecord, error) {
	return spaces.MarshalRecord(habitat_api.NetworkHabitatCredentialRolePolicy{
		Permissions: append([]string{}, permissions...),
	})
}

// credentialScopes parses raws into credential: scopes. Strictly, an entry that
// is not one is an [ErrNotCredentialPermission]; otherwise it is skipped, as a
// stored policy's entries are, so it grants nothing.
func credentialScopes(group syntax.DID, raws []string, strict bool) ([]scope.Scope, error) {
	var out []scope.Scope
	for _, raw := range raws {
		parsed, err := scope.Parse(raw, group)
		if err != nil {
			if strict {
				return nil, fmt.Errorf("%w: %q: %w", ErrNotCredentialPermission, raw, err)
			}
			continue
		}
		for _, s := range parsed {
			switch s.(type) {
			case scope.Credential:
				out = append(out, s)
			default:
				if strict {
					return nil, fmt.Errorf("%w: %q", ErrNotCredentialPermission, raw)
				}
			}
		}
	}
	return out, nil
}

// validCredentialPermissions checks that permissions fit a role policy record.
func validCredentialPermissions(group syntax.DID, permissions []string) error {
	if len(permissions) > maxPolicyPermissions {
		return fmt.Errorf("%w: too many permissions", ErrInvalidRecord)
	}
	for _, raw := range permissions {
		if len(raw) > maxPolicyPermissionLen {
			return fmt.Errorf("%w: permission exceeds size limit", ErrInvalidRecord)
		}
	}
	_, err := credentialScopes(group, permissions, true)
	return err
}

// credentialPolicyScopes is what a stored role policy grants. A record that
// does not decode, or an entry that does not parse to a credential: scope,
// grants nothing.
func credentialPolicyScopes(group syntax.DID, record *spaces.Record) []scope.Scope {
	var policy habitat_api.NetworkHabitatCredentialRolePolicy
	if err := decodeRecord(
		record.Value,
		CredentialRolePolicyCollection.String(),
		&policy,
	); err != nil {
		return nil
	}
	out, _ := credentialScopes(group, policy.Permissions, false)
	return out
}

// PutCredentialRolePolicy sets the credential permissions of role, which must
// exist, replacing any it had. Every permission must be a credential: scope.
// The record is written as the group.
func (s *Store) PutCredentialRolePolicy(
	ctx context.Context, group syntax.DID, role string, permissions []string,
) error {
	if err := validCredentialPermissions(group, permissions); err != nil {
		return err
	}
	value, err := newCredentialRolePolicy(permissions)
	if err != nil {
		return err
	}
	return s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		store := s.WithTx(tx)
		if _, err := store.getRole(ctx, group, role); errors.Is(err, spaces.ErrRecordNotFound) {
			return fmt.Errorf("%w: %q", ErrRoleNotFound, role)
		} else if err != nil {
			return fmt.Errorf("get role %q: %w", role, err)
		}
		if _, _, err := store.spaces.PutRecord(
			ctx, MembersSpace(group), group, CredentialRolePolicyCollection,
			syntax.RecordKey(role), value,
		); err != nil {
			return fmt.Errorf("put credential policy of role %q: %w", role, err)
		}
		return nil
	})
}

// DeleteCredentialRolePolicy removes the policy of role. There being none is
// not an error.
func (s *Store) DeleteCredentialRolePolicy(
	ctx context.Context, group syntax.DID, role string,
) error {
	return s.spaces.DeleteRecord(
		ctx, MembersSpace(group), group, CredentialRolePolicyCollection, role)
}

// ListCredentialRolePolicies returns each stored policy's permissions by role
// ID. A policy left behind by a role that no longer exists grants nothing, so
// it is left out.
func (s *Store) ListCredentialRolePolicies(
	ctx context.Context, group syntax.DID,
) (map[string][]string, error) {
	roleCollection := syntax.NSID(RoleCollection)
	roles, err := s.spaces.ListRecords(ctx, MembersSpace(group), group, &roleCollection)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	exists := make(map[string]bool, len(roles))
	for _, role := range roles {
		exists[role.Rkey.String()] = true
	}
	collection := CredentialRolePolicyCollection
	records, err := s.spaces.ListRecords(ctx, MembersSpace(group), group, &collection)
	if err != nil {
		return nil, fmt.Errorf("list credential policies: %w", err)
	}
	policies := make(map[string][]string, len(records))
	for _, record := range records {
		if !exists[record.Rkey.String()] {
			continue
		}
		var policy habitat_api.NetworkHabitatCredentialRolePolicy
		if err := decodeRecord(record.Value, collection.String(), &policy); err != nil {
			return nil, err
		}
		policies[record.Rkey.String()] = append([]string{}, policy.Permissions...)
	}
	return policies, nil
}

// AllowsCredential reports whether actor's roles in group permit action on
// connection of provider. The group account itself holds every permission.
func (s *Store) AllowsCredential(
	ctx context.Context,
	group, actor syntax.DID,
	provider, connection string,
	action scope.CredentialAction,
) (bool, error) {
	access, err := s.LoadAccess(ctx, group, actor)
	if err != nil {
		return false, err
	}
	return access.Member && access.Permissions.AllowsCredential(provider, connection, action), nil
}

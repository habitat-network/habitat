package atgrp

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// CredentialRolePolicyCollection holds the credential: permissions of each
// role, one record per role under the role's ID. Members write it as they
// write the role records beside it; see [recordWriteCheck.rolePolicy].
const CredentialRolePolicyCollection = habitat_syntax.CredentialRolePolicyCollection

// AdminCredentialPolicy is the credential permission of a group's admin role:
// every action on every provider's credentials.
const AdminCredentialPolicy = "credential:*?action=proxy&action=token&action=verify&action=manage"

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
// is not one is an [ErrInvalidRecord]; otherwise it is skipped, as a stored
// policy's entries are, so it grants nothing.
func credentialScopes(group syntax.DID, raws []string, strict bool) ([]scope.Scope, error) {
	var out []scope.Scope
	for _, raw := range raws {
		parsed, err := scope.Parse(raw, group)
		if err != nil {
			if strict {
				return nil, fmt.Errorf(
					"%w: not a credential permission %q: %w", ErrInvalidRecord, raw, err)
			}
			continue
		}
		for _, s := range parsed {
			switch s.(type) {
			case scope.Credential:
				out = append(out, s)
			default:
				if strict {
					return nil, fmt.Errorf(
						"%w: not a credential permission %q", ErrInvalidRecord, raw)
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

// deleteCredentialRolePolicy removes the policy of role, as the group. There
// being none is not an error.
func (s *Store) deleteCredentialRolePolicy(
	ctx context.Context, group syntax.DID, role string,
) error {
	return s.spaces.DeleteRecord(
		ctx, MembersSpace(group), group, CredentialRolePolicyCollection, role)
}

// storedCredentialPolicy returns the permissions of role's stored policy, or
// none when it has no policy.
func (s *Store) storedCredentialPolicy(
	ctx context.Context, group syntax.DID, role string,
) ([]string, error) {
	record, err := s.spaces.GetRecord(
		ctx, MembersSpace(group), group, CredentialRolePolicyCollection, syntax.RecordKey(role))
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get credential policy of role %q: %w", role, err)
	}
	var policy habitat_api.NetworkHabitatCredentialRolePolicy
	if err := decodeRecord(
		record.Value, CredentialRolePolicyCollection.String(), &policy,
	); err != nil {
		return nil, err
	}
	return policy.Permissions, nil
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

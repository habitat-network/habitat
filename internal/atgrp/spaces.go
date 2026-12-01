package atgrp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// The methods below manage a group's modality spaces: the spaces apps create
// under the group's DID, each with its own org.atgrp.policy. They are trusted
// primitives. The caller has already authorized the actor (the group account
// session's scopes, and [Store.ValidatePolicyChange] for policy changes), and
// each runs in the group's transaction so the space, the index entry in the
// members space and the writer set change together.

// CreateSpace creates a modality space in group with policy and lists it in
// the members space's index, unless the policy marks it unlisted. The group's
// meta and members spaces are created by [Provisioner.CreateGroup], not here.
func (s *Store) CreateSpace(
	ctx context.Context,
	group syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (uri habitat_syntax.SpaceURI, err error) {
	if habitat_syntax.IsAtgrpConfigurationSpaceType(spaceType) {
		return "", spaces.ErrReservedSpace
	}
	if policy.Type != spaces.PolicyAtgrp {
		return "", fmt.Errorf("%w: expected a group policy", spaces.ErrUnsupportedPolicy)
	}
	err = s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		uri, err = s.WithTx(tx).createSpace(ctx, group, spaceType, skey, policy)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("create group space: %w", err)
	}
	return uri, nil
}

// createSpace creates the space and its index entry. Run it inside
// WithGroupTx.
func (s *Store) createSpace(
	ctx context.Context,
	group syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, error) {
	// Storage needs a baseline policy on insert. The seed never leaves this
	// transaction: SetGroupSpacePolicy replaces and publishes it.
	uri, err := s.spaces.CreateSpace(
		ctx, group, spaceType, skey, spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	if err != nil {
		return "", err
	}
	if err := spaces.SetGroupSpacePolicy(ctx, s.spaces, uri, policy); err != nil {
		return "", err
	}
	return uri, s.syncIndex(ctx, uri, !policy.Unlisted)
}

// ErrMembersSpaceFixed is returned for a members space policy that doesn't let
// every member read and write there, or that opens it to anyone.
var ErrMembersSpaceFixed = errors.New(
	"member must read and write in the members space, and nobody else reads it",
)

// membersPolicyFixed reports whether policy keeps what the members space
// needs: members read the roster and write their confirmations, and the
// roster is not public.
func membersPolicyFixed(policy spaces.Policy) bool {
	if policy.PublicRead {
		return false
	}
	return slices.ContainsFunc(policy.Grants, func(g spaces.AtgrpGrant) bool {
		return g.Role == MemberRole && g.Read && g.Write
	})
}

// SetSpacePolicy replaces a group space's policy and keeps the index and the
// writer set in step: the space is listed or unlisted as the policy says, and
// writers whose roles no longer grant write are removed.
func (s *Store) SetSpacePolicy(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	policy spaces.Policy,
) error {
	if policy.Type != spaces.PolicyAtgrp {
		return fmt.Errorf("%w: expected a group policy", spaces.ErrUnsupportedPolicy)
	}
	group := uri.SpaceAuthority()
	if uri == MembersSpace(group) && !membersPolicyFixed(policy) {
		return ErrMembersSpaceFixed
	}
	err := s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		return s.WithTx(tx).applySpacePolicy(ctx, uri, policy)
	})
	if err != nil {
		return fmt.Errorf("set group space policy: %w", err)
	}
	return nil
}

// applySpacePolicy stores policy and keeps the index and writers in step. Run
// it inside WithGroupTx.
func (s *Store) applySpacePolicy(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	policy spaces.Policy,
) error {
	if err := spaces.SetGroupSpacePolicy(ctx, s.spaces, uri, policy); err != nil {
		return err
	}
	// Configuration spaces are never indexed, whatever their policy says.
	if !habitat_syntax.IsAtgrpConfigurationSpaceType(uri.SpaceType()) {
		if err := s.syncIndex(ctx, uri, !policy.Unlisted); err != nil {
			return err
		}
	}
	return s.reconcileSpaceWriters(ctx, uri)
}

// DeleteSpace deletes a group's modality space and removes its index entry.
func (s *Store) DeleteSpace(ctx context.Context, uri habitat_syntax.SpaceURI) error {
	if habitat_syntax.IsAtgrpConfigurationSpaceType(uri.SpaceType()) {
		return spaces.ErrReservedSpace
	}
	err := s.WithGroupTx(ctx, uri.SpaceAuthority(), func(tx *gorm.DB) error {
		return s.WithTx(tx).deleteSpace(ctx, uri)
	})
	if err != nil {
		return fmt.Errorf("delete group space: %w", err)
	}
	return nil
}

// deleteSpace deletes the space and its index entry. Run it inside
// WithGroupTx.
func (s *Store) deleteSpace(ctx context.Context, uri habitat_syntax.SpaceURI) error {
	if err := s.spaces.DeleteSpace(ctx, uri); err != nil {
		return err
	}
	return s.syncIndex(ctx, uri, false)
}

// ReconcileMemberWriters removes member from the writer set of every space in
// group whose policy no longer grants write to their current roles. Call it
// after a membership or role change commits state, in the same transaction.
func (s *Store) ReconcileMemberWriters(ctx context.Context, group, member syntax.DID) error {
	if member == group {
		return nil
	}
	written, err := s.spaces.ListSpaces(ctx, member, &group, nil)
	if err != nil {
		return err
	}
	access, err := s.LoadAccess(ctx, group, member)
	if err != nil {
		return err
	}
	for _, uri := range written {
		if err := s.removeIfNoWrite(ctx, uri, member, access); err != nil {
			return err
		}
	}
	return nil
}

// reconcileSpaceWriters removes the writers of uri whose current roles don't
// grant write under its policy.
func (s *Store) reconcileSpaceWriters(ctx context.Context, uri habitat_syntax.SpaceURI) error {
	group := uri.SpaceAuthority()
	repos, err := s.spaces.ListRepos(ctx, uri)
	if err != nil {
		return err
	}
	for _, repo := range repos {
		if repo.DID == group {
			continue
		}
		access, err := s.LoadAccess(ctx, group, repo.DID)
		if err != nil {
			return err
		}
		if err := s.removeIfNoWrite(ctx, uri, repo.DID, access); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) removeIfNoWrite(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	writer syntax.DID,
	access Access,
) error {
	policy, err := s.spaces.GetSpacePolicy(ctx, uri)
	if err != nil {
		return err
	}
	if policy.Type != spaces.PolicyAtgrp {
		return nil
	}
	if _, write := access.PersonalSpaceAccess(uri, policy); write {
		return nil
	}
	return s.spaces.RemoveWriter(ctx, uri, writer)
}

// syncIndex makes the members space's index list uri exactly when listed is
// set. The index is a discovery aid, never an authorization source.
func (s *Store) syncIndex(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	listed bool,
) error {
	group := uri.SpaceAuthority()
	members := MembersSpace(group)
	collection := habitat_syntax.AtgrpSpaceCollection
	entries, err := s.spaces.ListRecords(ctx, members, group, &collection)
	if err != nil {
		return fmt.Errorf("list space index: %w", err)
	}
	var keys []syntax.RecordKey
	for _, entry := range entries {
		var indexed atgrp_api.OrgAtgrpSpace
		if err := decodeRecord(entry.Value, string(collection), &indexed); err != nil {
			return err
		}
		if habitat_syntax.SpaceURI(indexed.Space).Canonical() == uri.Canonical() {
			keys = append(keys, entry.Rkey)
		}
	}
	if listed && len(keys) == 0 {
		value, err := spaces.MarshalRecord(atgrp_api.OrgAtgrpSpace{
			Space: uri.AtSpace().String(), CreatedAt: time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			return err
		}
		_, _, err = s.spaces.PutRecord(ctx, members, group, collection, "", value)
		return err
	}
	if listed {
		keys = keys[1:]
	}
	for _, key := range keys {
		err := s.spaces.DeleteRecord(ctx, members, group, collection, key.String())
		if err != nil && !errors.Is(err, spaces.ErrRecordNotFound) {
			return err
		}
	}
	return nil
}

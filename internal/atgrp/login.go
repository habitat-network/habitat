package atgrp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// IsGroup reports whether did is a group: an account with a members space.
func (s *Store) IsGroup(ctx context.Context, did syntax.DID) (bool, error) {
	return s.spaces.CheckSpaceExists(ctx, MembersSpace(did))
}

// IsMember reports whether actor is a confirmed member of group, so may
// authorize a session for it.
func (s *Store) IsMember(ctx context.Context, group, actor syntax.DID) (bool, error) {
	access, err := s.LoadAccess(ctx, group, actor)
	if err != nil {
		return false, err
	}
	return access.Member, nil
}

// About returns the group's public profile.
func (s *Store) About(ctx context.Context, group syntax.DID) (atgrp_api.OrgAtgrpAbout, error) {
	meta := habitat_syntax.ConstructSpaceURI(group, habitat_syntax.AtgrpMetaSpaceType, "self")
	record, err := s.spaces.GetRecord(ctx, meta, group, AboutCollection, "self")
	if err != nil {
		return atgrp_api.OrgAtgrpAbout{}, fmt.Errorf("get group about: %w", err)
	}
	var about atgrp_api.OrgAtgrpAbout
	if err := decodeRecord(record.Value, AboutCollection, &about); err != nil {
		return atgrp_api.OrgAtgrpAbout{}, err
	}
	return about, nil
}

// HasAppAccess reports whether clientID was approved to act as group: the
// group's members space holds its app-access record.
func (s *Store) HasAppAccess(
	ctx context.Context, group syntax.DID, clientID string,
) (bool, error) {
	rkey, err := habitat_syntax.AppAccessRkey(clientID)
	if err != nil {
		// No record can have this key.
		return false, nil
	}
	_, err = s.spaces.GetRecord(
		ctx, MembersSpace(group), group, habitat_syntax.AppAccessCollection, rkey,
	)
	switch {
	case errors.Is(err, spaces.ErrRecordNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("get app access record: %w", err)
	}
	return true, nil
}

// RecordAppAccess notes, in the group's members space, that clientID was
// approved to act as group with scopes, overwriting any earlier note. It is
// for display: space access is decided by each space's policy.
func (s *Store) RecordAppAccess(
	ctx context.Context, group syntax.DID, clientID string, scopes []string,
) error {
	rkey, err := habitat_syntax.AppAccessRkey(clientID)
	if err != nil {
		return fmt.Errorf("construct app access rkey: %w", err)
	}
	value, err := spaces.MarshalRecord(habitat_api.NetworkHabitatSpaceAppAccess{
		ClientId:  clientID,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Scopes:    scopes,
	})
	if err != nil {
		return fmt.Errorf("marshal app access record: %w", err)
	}
	if _, _, err := s.spaces.PutRecord(
		ctx, MembersSpace(group), group, habitat_syntax.AppAccessCollection, rkey, value,
	); err != nil {
		return fmt.Errorf("put app access record: %w", err)
	}
	return nil
}

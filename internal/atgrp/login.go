package atgrp

import (
	"context"
	"fmt"
	"slices"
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

// membershipsAmongBatch bounds how many membership records one query of
// [Store.MembershipsAmong] fetches, under the bind-variable limits of both
// dialects.
const membershipsAmongBatch = 500

// MembershipsAmong returns, for each of dids that is a member of group as
// [Store.IsMember] answers, the membership's stamp: its createdAt, which a
// role change keeps and which differs for every membership, so leaving and
// rejoining changes it. The group itself is a member, with an empty stamp.
// It runs one query per 500 dids. A membership is read but its roles are not
// loaded, so a member whose role records are unreadable counts here where
// IsMember would fail.
func (s *Store) MembershipsAmong(
	ctx context.Context, group syntax.DID, dids []syntax.DID,
) (map[syntax.DID]string, error) {
	members := make(map[syntax.DID]string)
	space := MembersSpace(group)
	var uris []habitat_syntax.SpaceRecordURI
	for _, did := range dids {
		switch {
		case group == "" || did == "":
			continue
		case did == group:
			members[did] = ""
			continue
		}
		key, err := memberKey(group, did)
		if err != nil {
			return nil, err
		}
		uris = append(uris, habitat_syntax.ConstructSpaceRecordURI(
			space, group, MembershipCollection, key))
	}
	for batch := range slices.Chunk(uris, membershipsAmongBatch) {
		records, err := s.spaces.GetRecords(ctx, batch)
		if err != nil {
			return nil, fmt.Errorf("get memberships: %w", err)
		}
		for i := range records {
			membership, err := readMembership(space, &records[i])
			if err != nil {
				return nil, err
			}
			members[syntax.DID(records[i].Rkey)] = membership.CreatedAt
		}
	}
	return members, nil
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

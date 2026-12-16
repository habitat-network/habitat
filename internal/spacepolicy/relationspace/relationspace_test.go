package relationspace_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var space = habitat_syntax.ConstructSpaceURI("did:plc:owner", "com.example.docs", "self")

// fakeRoles grants each DID exactly the listed roles.
type fakeRoles map[syntax.DID][]habitat_syntax.SpaceRole

func (f fakeRoles) CheckUserHasSpaceRole(
	_ context.Context,
	did syntax.DID,
	_ habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) (bool, error) {
	for _, r := range f[did] {
		if r == role {
			return true, nil
		}
	}
	return false, nil
}

func TestParseDropsConfiguration(t *testing.T) {
	cfg, err := relationspace.New(fakeRoles{}, nil).Parse(json.RawMessage(
		`{"$type":"network.habitat.relationspace.policy","publicRead":true}`))
	require.NoError(t, err)
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.JSONEq(t, `{"$type":"network.habitat.relationspace.policy"}`, string(raw))
}

func (f fakeRoles) ListUserSubjects(
	_ context.Context,
	_ habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) ([]syntax.DID, error) {
	var dids []syntax.DID
	for did, roles := range f {
		if slices.Contains(roles, role) {
			dids = append(dids, did)
		}
	}
	slices.Sort(dids)
	return dids, nil
}

func TestCheckMapsActionsToRoles(t *testing.T) {
	alice := syntax.DID("did:plc:alice")
	owner := syntax.DID("did:plc:owner-role")
	roles := fakeRoles{
		alice: {
			habitat_syntax.SpaceRoleReader,
			habitat_syntax.SpaceRoleWriter,
			habitat_syntax.SpaceRoleManager,
		},
		owner: {habitat_syntax.SpaceRoleOwner},
	}
	cfg, err := relationspace.New(roles, nil).Parse(nil)
	require.NoError(t, err)
	tests := []struct {
		actor  spacepolicy.Actor
		action spacepolicy.Action
		want   bool
	}{
		{spacepolicy.UserActor{DID: alice}, spacepolicy.ActionRead, true},
		{spacepolicy.UserActor{DID: alice}, spacepolicy.ActionWrite, true},
		{spacepolicy.UserActor{DID: alice}, spacepolicy.ActionManage, false},
		{spacepolicy.UserActor{DID: owner}, spacepolicy.ActionManage, true},
		{spacepolicy.UserActor{DID: "did:plc:bob"}, spacepolicy.ActionRead, false},
		{spacepolicy.AnonymousActor{}, spacepolicy.ActionRead, false},
	}
	for _, tt := range tests {
		got, err := cfg.Check(t.Context(), spacepolicy.Request{
			Space: space, Actor: tt.actor, Action: tt.action,
		})
		require.NoError(t, err)
		require.Equal(t, tt.want, got.Allowed, "%v %s", tt.actor, tt.action)
	}
}

func TestType(t *testing.T) {
	p := relationspace.New(fakeRoles{}, nil)
	require.Equal(t, relationspace.Type, p.Type())
	cfg, err := p.Parse(nil)
	require.NoError(t, err)
	require.Equal(t, relationspace.Type, cfg.Type())
}

func TestReadersListsReaderRoleHolders(t *testing.T) {
	alice, bob := syntax.DID("did:plc:alice"), syntax.DID("did:plc:bob")
	roles := fakeRoles{
		alice: {habitat_syntax.SpaceRoleReader},
		bob:   {habitat_syntax.SpaceRoleWriter},
	}
	cfg, err := relationspace.New(roles, nil).Parse(nil)
	require.NoError(t, err)
	got, err := cfg.Readers(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, spacepolicy.Audience{Users: []syntax.DID{alice}}, got)
}

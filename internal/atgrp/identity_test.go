package atgrp

import (
	"encoding/json"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestEnsureIdentitySpaceCreatesOnce(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()

	first, err := s.EnsureIdentitySpace(ctx, testGroup)
	require.NoError(t, err)
	require.Equal(t, IdentitySpace(testGroup), first)
	require.Equal(t, habitat_syntax.IdentitySpaceType, first.SpaceType())
	require.Equal(t, habitat_syntax.SpaceKey("self"), first.SpaceKey())

	second, err := s.EnsureIdentitySpace(ctx, testGroup)
	require.NoError(t, err)
	require.Equal(t, first, second)

	group := testGroup
	listed, err := repo.ListSpaces(ctx, testGroup, &group, nil)
	require.NoError(t, err)
	count := 0
	for _, uri := range listed {
		if uri == first {
			count++
		}
	}
	require.Equal(t, 1, count, "one space row")
	require.NotContains(t, indexed(t, repo, testGroup), string(first), "unlisted")

	policy, err := repo.GetSpacePolicy(ctx, first)
	require.NoError(t, err)
	require.Equal(t, spaces.PolicyAtgrp, policy.Type)
	require.True(t, policy.Unlisted)
	require.Empty(t, policy.Grants, "host only: no role is granted anything")
}

// An identity space stored with the old admin read grant is rewritten to the
// host-only policy the next time host code ensures it, record included.
func TestEnsureIdentitySpaceDropsOldAdminGrant(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	uri, err := s.EnsureIdentitySpace(ctx, testGroup)
	require.NoError(t, err)
	old := spaces.Policy{
		Type: spaces.PolicyAtgrp, Unlisted: true,
		Grants: []spaces.AtgrpGrant{{Role: AdminRole, Read: true}},
	}
	require.NoError(t, s.WithGroupTx(ctx, testGroup, func(tx *gorm.DB) error {
		return spaces.SetGroupSpacePolicy(ctx, repo.WithTx(tx), uri, old)
	}))
	stored, err := repo.GetSpacePolicy(ctx, uri)
	require.NoError(t, err)
	require.Equal(t, old.Grants, stored.Grants, "the old grant is in place")

	again, err := s.EnsureIdentitySpace(ctx, testGroup)
	require.NoError(t, err)
	require.Equal(t, uri, again)
	stored, err = repo.GetSpacePolicy(ctx, uri)
	require.NoError(t, err)
	require.Empty(t, stored.Grants)
	require.True(t, stored.Unlisted)
	record, err := repo.GetRecord(
		ctx, uri, testGroup, habitat_syntax.SpacePolicyCollection, "self",
	)
	require.NoError(t, err)
	published, err := json.Marshal(record.Value)
	require.NoError(t, err)
	require.NotContains(t, string(published), AdminRole, "the published policy too")
	require.NotContains(t, indexed(t, repo, testGroup), string(uri), "still unlisted")
}

func TestIdentitySpaceReadableByTheGroupOnly(t *testing.T) {
	db := db_testutil.NewDB(t, spaces.Models(), hive.Models(), memberspace.Models())
	repo := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	hve, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	store := NewStore(db, repo)
	ctx := t.Context()

	group, err := NewProvisioner(db, repo, hve).CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	require.NoError(t, store.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		_, err := store.WithTx(tx).CreateMembership(ctx, group, member, []string{MemberRole})
		return err
	}))
	value, err := spaces.MarshalRecord(
		atgrp_api.OrgAtgrpConfirmation{CreatedAt: "2026-11-30T00:00:00Z"},
	)
	require.NoError(t, err)
	_, _, err = repo.PutRecord(
		ctx,
		MembersSpace(group),
		member,
		ConfirmationCollection,
		"self",
		value,
	)
	require.NoError(t, err)

	registry, err := policies.NewRegistry(policies.Deps{
		Spaces:      repo,
		Members:     memberspace.NewStore(db),
		MemberHooks: spacepolicy.NoHooks{},
		Managing:    managedspace.Disabled{},
		Groups:      store,
	})
	require.NoError(t, err)
	enforcer := policies.NewEnforcer(registry, repo, nil, "did:web:pear.example.com")

	identity, err := store.EnsureIdentitySpace(ctx, group)
	require.NoError(t, err)
	can := func(who syntax.DID, action spacepolicy.Action) bool {
		t.Helper()
		decision, err := enforcer.Authorize(ctx, spacepolicy.Request{
			Space: identity, Actor: spacepolicy.UserActor{DID: who}, Action: action,
		})
		require.NoError(t, err)
		return decision.Allowed
	}
	require.True(t, can(group, spacepolicy.ActionRead), "the group reads its own space")
	require.False(t, can(creator, spacepolicy.ActionRead), "an admin does not")
	require.False(t, can(member, spacepolicy.ActionRead), "a plain member does not")
	require.False(t, can(creator, spacepolicy.ActionWrite))
	require.False(t, can(member, spacepolicy.ActionWrite))

	// A space still carrying the admin read grant it was first created with
	// is host-only all the same.
	require.NoError(t, store.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		return spaces.SetGroupSpacePolicy(ctx, repo.WithTx(tx), identity, spaces.Policy{
			Type: spaces.PolicyAtgrp, Unlisted: true,
			Grants: []spaces.AtgrpGrant{{Role: AdminRole, Read: true, Write: true}},
		})
	}))
	stored, err := repo.GetSpacePolicy(ctx, identity)
	require.NoError(t, err)
	require.NotEmpty(t, stored.Grants)
	require.False(t, can(creator, spacepolicy.ActionRead), "the stale grant admits no admin")
	require.False(t, can(creator, spacepolicy.ActionWrite))
	require.True(t, can(group, spacepolicy.ActionRead))
}

func TestApplyGroupWritesRefusesIdentitySpace(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	identity, err := s.EnsureIdentitySpace(ctx, testGroup)
	require.NoError(t, err)
	scopes := held(
		[]string{"space:*?authority=*&collection=*&action=create&action=update&action=delete"},
	)
	value := spaces_testutil.MustMarshalRecord(t, map[string]any{"n": 1})
	_, err = s.ApplyGroupWrites(ctx, identity, creator, scopes, []spaces.Write{{
		Action: spaces.WriteCreate, Collection: habitat_syntax.IdentityLinkCollection,
		Rkey: "abc", Value: value,
	}})
	require.ErrorIs(t, err, spaces.ErrReservedSpace)
	collection := habitat_syntax.IdentityLinkCollection
	records, err := repo.ListRecords(ctx, identity, testGroup, &collection)
	require.NoError(t, err)
	require.Empty(t, records)
}

func TestGroupSpaceWritesRefuseIdentityType(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	policy := spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: AdminRole, Read: true, Write: true}},
	}
	token := held([]string{
		"space:*?authority=*&collection=*&action=create&action=update&action=delete" +
			"&manage=create&manage=update&manage=delete",
	})
	_, err := s.CreateSpaceAs(
		ctx, testGroup, creator, token, habitat_syntax.IdentitySpaceType, "other", policy,
	)
	require.ErrorIs(t, err, spaces.ErrReservedSpace)

	identity, err := s.EnsureIdentitySpace(ctx, testGroup)
	require.NoError(t, err)
	require.ErrorIs(
		t, s.UpdateSpacePolicyAs(ctx, identity, creator, token, policy), spaces.ErrReservedSpace,
	)
	require.ErrorIs(t, s.DeleteSpaceAs(ctx, identity, creator, token), spaces.ErrReservedSpace)
}

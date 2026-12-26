package atgrp

import (
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	notify_testutil "github.com/habitat-network/habitat/internal/notify/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	atgrp_policy "github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	testGroup = syntax.DID("did:plc:testgroup")
	creator   = syntax.DID("did:plc:creator")
	member    = syntax.DID("did:plc:member")
)

func testGroupStore(t *testing.T) (*Store, *spaces.Store) {
	t.Helper()
	return testGroupStoreWithNotifications(t, &notify_testutil.TestNotifier{})
}

func testGroupStoreWithNotifications(
	t *testing.T,
	notifications *notify_testutil.TestNotifier,
) (*Store, *spaces.Store) {
	t.Helper()
	db := db_testutil.NewDB(t, spaces.Models())
	repo := spaces_testutil.NewTestStore(
		t,
		spaces_testutil.WithDB(db),
		spaces_testutil.WithListener(notifications.Listen),
	)
	_, err := repo.CreateSpace(
		t.Context(),
		testGroup,
		MembersSpaceType,
		"self",
		spaces.Policy{Type: spaces.PolicyRelationSpace},
	)
	require.NoError(t, err)
	s := NewStore(db, repo)
	require.NoError(t, s.WithGroupTx(t.Context(), testGroup, func(tx *gorm.DB) error {
		return s.WithTx(tx).Bootstrap(t.Context(), testGroup, creator)
	}))
	return s, repo
}

func TestEnforcerUsesMembershipRoles(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	uri := MembersSpace(testGroup)
	require.NoError(t, spaces.SetGroupSpacePolicy(ctx, repo, uri, spaces.Policy{
		Type: spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{
			{Role: MemberRole, Read: true, Write: true},
		},
	}))
	registry, err := spacepolicy.NewRegistry(atgrp_policy.New(s))
	require.NoError(t, err)
	enforcer := spacepolicy.NewEnforcer(repo, registry, spacepolicy.SpaceOwnerAuthority{})
	check := func(did syntax.DID, want bool) {
		t.Helper()
		for _, action := range []spacepolicy.Action{spacepolicy.ActionRead, spacepolicy.ActionWrite} {
			decision, err := enforcer.Authorize(ctx, spacepolicy.Request{
				Space: uri, Actor: spacepolicy.UserActor{DID: did}, Action: action,
			})
			require.NoError(t, err)
			require.Equal(t, want, decision.Allowed, "%s: %s", did, action)
		}
	}

	// The default role confers nothing unless actually assigned.
	check(member, false)
	admit(t, s, member)
	check(member, false)
	require.NoError(t, s.DeleteMembership(ctx, testGroup, member))
	admit(t, s, member, MemberRole)

	inRoster, err := s.IsConfirmedMember(ctx, testGroup, member)
	require.NoError(t, err)
	require.False(t, inRoster)
	check(member, true)
	require.NoError(t, s.DeleteMembership(ctx, testGroup, member))
	check(member, false)
	check(testGroup, true)
}

func putTestRole(t *testing.T, repo *spaces.Store, key string, role atgrp_api.OrgAtgrpRole) {
	t.Helper()
	_, _, err := repo.PutRecord(
		t.Context(), MembersSpace(testGroup), testGroup, RoleCollection, syntax.RecordKey(key),
		spaces_testutil.MustMarshalRecord(t, role),
	)
	require.NoError(t, err)
}

func admit(t *testing.T, s *Store, did syntax.DID, roles ...string) {
	t.Helper()
	require.NoError(t, s.WithGroupTx(t.Context(), testGroup, func(tx *gorm.DB) error {
		_, err := s.WithTx(tx).CreateMembership(t.Context(), testGroup, did, roles)
		return err
	}))
}

func TestStoreBootstrapAndConfirmation(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	defaults, err := s.DefaultRoles(ctx, testGroup)
	require.NoError(t, err)
	require.Equal(t, []string{MemberRole}, defaults)

	created, err := s.GetMembership(ctx, testGroup, creator)
	require.NoError(t, err)
	require.Equal(t, []string{AdminRole, MemberRole}, created.Roles)
	require.NotEmpty(t, created.Ref.Cid)
	require.Equal(
		t,
		"at:space/did:plc:testgroup/org.atgrp.members/self/did:plc:testgroup/org.atgrp.membership/did:plc:creator",
		created.Ref.Uri,
	)
	access, err := s.LoadAccess(ctx, testGroup, creator)
	require.NoError(t, err)
	require.True(t, access.Member)
	require.True(t, access.CanAssignRole("created-later"))
	require.True(
		t,
		access.Permissions.AllowsRecord(MembersSpace(testGroup), RoleCollection, "update"),
	)
	confirmed, err := s.IsConfirmedMember(ctx, testGroup, creator)
	require.NoError(t, err)
	require.False(t, confirmed, "bootstrap must not author a member's confirmation")

	record := spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpConfirmation{
		CreatedAt: "2026-11-27T00:00:00Z",
	})
	_, _, err = repo.PutRecord(
		ctx,
		MembersSpace(testGroup),
		testGroup,
		ConfirmationCollection,
		"self",
		record,
	)
	require.NoError(t, err)
	confirmed, err = s.IsConfirmedMember(ctx, testGroup, creator)
	require.NoError(t, err)
	require.False(t, confirmed, "a confirmation must be authored by its member")

	_, _, err = repo.PutRecord(
		ctx,
		MembersSpace(testGroup),
		creator,
		ConfirmationCollection,
		"self",
		record,
	)
	require.NoError(t, err)
	confirmed, err = s.IsConfirmedMember(ctx, testGroup, creator)
	require.NoError(t, err)
	require.True(t, confirmed)

	_, _, err = repo.PutRecord(
		ctx,
		MembersSpace(testGroup),
		member,
		ConfirmationCollection,
		"self",
		record,
	)
	require.NoError(t, err)
	confirmed, err = s.IsConfirmedMember(ctx, testGroup, member)
	require.NoError(t, err)
	require.False(t, confirmed, "an unpaired confirmation must not appear in the roster")
	access, err = s.LoadAccess(ctx, testGroup, member)
	require.NoError(t, err)
	require.False(t, access.Member)
}

func TestCreateMembershipIsCreateOnlyAndTransactional(t *testing.T) {
	notifications := &notify_testutil.TestNotifier{}
	s, _ := testGroupStoreWithNotifications(t, notifications)
	ctx := t.Context()
	require.Len(
		t, notifications.Writes, 2,
		"bootstrap commits one write to the members space and one to the metadata space",
	)
	wantRollback := errors.New("reject later redemption write")
	err := s.WithGroupTx(ctx, testGroup, func(tx *gorm.DB) error {
		transaction := s.WithTx(tx)
		ref, err := transaction.CreateMembership(ctx, testGroup, member, nil)
		require.NoError(t, err)
		membership, err := transaction.GetMembership(ctx, testGroup, member)
		require.NoError(t, err)
		require.NotNil(t, membership.Roles)
		require.Empty(t, membership.Roles)
		require.Equal(t, ref, membership.Ref)
		return wantRollback
	})
	require.ErrorIs(t, err, wantRollback)
	// Notification timing inside an outer transaction is covered once
	// post-commit delivery lands (#1529); only state is asserted here.
	_, err = s.GetMembership(ctx, testGroup, member)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)

	admit(t, s, member, MemberRole)
	before, err := s.GetMembership(ctx, testGroup, member)
	require.NoError(t, err)
	err = s.WithGroupTx(ctx, testGroup, func(tx *gorm.DB) error {
		_, err := s.WithTx(tx).CreateMembership(ctx, testGroup, member, []string{AdminRole})
		return err
	})
	require.ErrorIs(t, err, spaces.ErrRecordAlreadyExists)
	after, err := s.GetMembership(ctx, testGroup, member)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestLeaveProtectsEffectiveLastAdmin(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	leave := func(did syntax.DID) error {
		return s.WithGroupTx(ctx, testGroup, func(tx *gorm.DB) error {
			return s.WithTx(tx).DeleteMembership(ctx, testGroup, did)
		})
	}
	require.ErrorIs(t, leave(creator), ErrLastAdmin)

	putTestRole(t, repo, "backup", atgrp_api.OrgAtgrpRole{
		CanAssign: []string{"*"},
	})
	require.NoError(t, spaces.SetGroupSpacePolicy(ctx, repo, MembersSpace(testGroup), spaces.Policy{
		Type: spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{
			Role: "backup", Permissions: []string{"include:org.atgrp.authManageAdmin"},
		}},
	}))
	admit(t, s, member, "backup")
	require.NoError(t, leave(creator))
	require.NoError(t, leave(creator))
	access, err := s.LoadAccess(ctx, testGroup, creator)
	require.NoError(t, err)
	require.False(t, access.Member)
	require.ErrorIs(t, leave(member), ErrLastAdmin)
}

func TestConcurrentLeavesKeepAnAdmin(t *testing.T) {
	s, _ := testGroupStore(t)
	admit(t, s, member, AdminRole)
	ctx := t.Context()
	results := make(chan error, 2)
	for _, did := range []syntax.DID{creator, member} {
		go func() {
			results <- s.WithGroupTx(ctx, testGroup, func(tx *gorm.DB) error {
				return s.WithTx(tx).DeleteMembership(ctx, testGroup, did)
			})
		}()
	}
	first, second := <-results, <-results
	if first == nil {
		require.ErrorIs(t, second, ErrLastAdmin)
	} else {
		require.ErrorIs(t, first, ErrLastAdmin)
		require.NoError(t, second)
	}
}

func TestScopeNarrowingUsesCurrentRoleAndPolicy(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	space := habitat_syntax.ConstructSpaceURI(testGroup, "org.example.forum", "hidden")
	_, err := repo.CreateSpace(
		ctx,
		testGroup,
		space.SpaceType(),
		space.SpaceKey(),
		spaces.Policy{Type: spaces.PolicyRelationSpace},
	)
	require.NoError(t, err)
	policy := spaces.Policy{
		Type:       spaces.PolicyAtgrp,
		Unlisted:   true,
		PublicRead: true,
		Grants: []spaces.AtgrpGrant{
			{
				Role: "writer", Write: true,
				Permissions: []string{"space:*?collection=org.example.post&action=update"},
			},
		},
	}
	require.NoError(t, spaces.SetGroupSpacePolicy(ctx, repo, space, policy))
	putTestRole(t, repo, "writer", atgrp_api.OrgAtgrpRole{CanAssign: []string{MemberRole}})
	admit(t, s, member, "writer")

	requested := []string{"atproto", "space:*?collection=*&action=create&action=update"}
	scopes, err := s.AuthorizeGroupScopes(ctx, testGroup, member, requested)
	require.NoError(t, err)
	require.Equal(
		t,
		[]string{
			"atproto",
			"space:org.example.forum?action=update&collection=org.example.post&skey=hidden",
		},
		scopes,
	)
	access, err := s.LoadAccess(ctx, testGroup, member)
	require.NoError(t, err)
	require.True(t, access.CanChangeRoles(nil, []string{MemberRole}))
	require.False(t, access.CanChangeRoles([]string{AdminRole}, nil))
	require.False(t, access.CanAssignRole(wildcard))
	gotRead, gotWrite := access.PersonalSpaceAccess(space, policy)
	require.True(t, gotRead)
	require.True(t, gotWrite)

	require.NoError(
		t,
		repo.DeleteRecord(ctx, MembersSpace(testGroup), testGroup, RoleCollection, "writer"),
	)
	scopes, err = s.AuthorizeGroupScopes(ctx, testGroup, member, scopes)
	require.NoError(t, err)
	require.Equal(t, []string{"atproto"}, scopes)
	access, err = s.LoadAccess(ctx, testGroup, member)
	require.NoError(t, err)
	require.True(t, access.Member)
	require.Empty(t, access.Roles)
	gotRead, gotWrite = access.PersonalSpaceAccess(space, policy)
	require.True(t, gotRead)
	require.False(t, gotWrite)
}

func TestStoreAuthorizeGroupScopesKeepsMCP(t *testing.T) {
	s, _ := testGroupStore(t)
	admit(t, s, member)
	got, err := s.AuthorizeGroupScopes(t.Context(), testGroup, member, []string{"atproto", "mcp"})
	require.NoError(t, err)
	require.Equal(t, []string{"atproto", "mcp"}, got)
	got, err = s.AuthorizeGroupScopes(t.Context(), testGroup, "did:plc:stranger", []string{"mcp"})
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestStoreMemberSpacesListsConfirmedMemberships(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	confirm := func(did syntax.DID) {
		t.Helper()
		_, _, err := repo.PutRecord(
			ctx, MembersSpace(testGroup), did, ConfirmationCollection, "self",
			spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpConfirmation{
				CreatedAt: "2026-11-30T00:00:00Z",
			}),
		)
		require.NoError(t, err)
	}

	listed, err := s.MemberSpaces(ctx, creator)
	require.NoError(t, err)
	require.Empty(t, listed, "a membership counts once its member confirms it")

	confirm(creator)
	listed, err = s.MemberSpaces(ctx, creator)
	require.NoError(t, err)
	require.Equal(t, []habitat_syntax.SpaceURI{MembersSpace(testGroup)}, listed)

	listed, err = s.MemberSpaces(ctx, testGroup)
	require.NoError(t, err)
	require.Empty(t, listed, "a group isn't a member of itself")

	confirm(member)
	listed, err = s.MemberSpaces(ctx, member)
	require.NoError(t, err)
	require.Empty(t, listed, "a confirmation without a membership is not membership")
}

func TestDefaultRolesAlwaysIncludeMember(t *testing.T) {
	s, repo := testGroupStore(t)
	putTestRole(t, repo, "helper", atgrp_api.OrgAtgrpRole{Default: true})
	putTestRole(t, repo, MemberRole, atgrp_api.OrgAtgrpRole{})
	defaults, err := s.DefaultRoles(t.Context(), testGroup)
	require.NoError(t, err)
	require.Equal(t, []string{"helper", MemberRole}, defaults)
}

func TestStoreMembersListsMembershipRecords(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	members, err := s.Members(ctx, testGroup)
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{creator}, members, "bootstrap admits the creator")

	_, err = s.CreateMembership(ctx, testGroup, member, []string{MemberRole})
	require.NoError(t, err)
	members, err = s.Members(ctx, testGroup)
	require.NoError(t, err)
	require.ElementsMatch(t, []syntax.DID{creator, member}, members,
		"unconfirmed memberships count")
}

func TestScopeNarrowingKeepsFullyHeldScopesAsRequested(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	admin := syntax.DID("did:plc:admin")
	admit(t, s, admin, AdminRole)

	// A session's token carries its scopes, so a permission set an admin
	// holds in full stays one scope rather than every operation it names.
	requested := []string{
		"atproto",
		"include:network.habitat.authGroup",
		"space:*?authority=*&action=read",
	}
	scopes, err := s.AuthorizeGroupScopes(ctx, testGroup, admin, requested)
	require.NoError(t, err)
	require.Equal(t, requested, scopes)
}

func TestScopeNarrowingExpandsScopesWithPartsNotOffered(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	admin := syntax.DID("did:plc:admin")
	admit(t, s, admin, AdminRole)

	// Group sessions write no labeler records, so the scope narrows to its
	// other collection.
	requested := []string{
		"space:org.example.forum?collection=org.atgrp.labeler&collection=org.example.post&action=create",
	}
	scopes, err := s.AuthorizeGroupScopes(ctx, testGroup, admin, requested)
	require.NoError(t, err)
	require.Equal(
		t,
		[]string{"space:org.example.forum?action=create&collection=org.example.post"},
		scopes,
	)
}

func TestBootstrapCreatesMetadataSpace(t *testing.T) {
	_, repo := testGroupStore(t)

	// Spaces relate to the metadata space to reach every member, so it is
	// there from the start, before any member's email is recorded.
	policy, err := repo.GetSpacePolicy(t.Context(), MetadataSpace(testGroup))
	require.NoError(t, err)
	require.Equal(t, metadataPolicy, policy)
}

package manager_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spaces"

	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	orgID     = syntax.DID("did:plc:org")
	owner     = syntax.DID("did:plc:owner")
	alice     = syntax.DID("did:plc:alice")
	groupType = syntax.NSID("network.habitat.group")
)

// testManager is a manager with the stores it was built over, for tests that
// look behind it.
type testManager struct {
	*manager.Manager
	lifecycle *spacepolicy.Lifecycle
	db        *gorm.DB
	spaces    *spaces.Store
	perms     perms.Store
}

func (m *testManager) CreateSpace(
	ctx context.Context,
	authority syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, error) {
	return m.lifecycle.Create(ctx, authority, spaceType, skey, policy)
}

func (m *testManager) DeleteSpace(ctx context.Context, uri habitat_syntax.SpaceURI) error {
	return m.lifecycle.Delete(ctx, uri)
}

func newTestStore(t *testing.T) *testManager {
	t.Helper()

	db := pear_testutil.NewPearDB(t)
	fga, err := fgastore.NewMemory(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = fga.Close() })

	spacesStore := spaces_testutil.NewTestStore(
		t,
		spaces_testutil.WithDB(db),
		spaces_testutil.WithFGA(fga),
	)
	permsStore := perms.NewStore(db, spacesStore, fga, nil)
	return buildManager(t, db, spacesStore, permsStore)
}

func buildManager(
	t *testing.T,
	db *gorm.DB,
	spacesStore *spaces.Store,
	permsStore perms.Store,
) *testManager {
	t.Helper()
	members := memberspace.NewStore(db)
	publisher := memberspace.NewPublisher(spacesStore, members)
	registry, _, err := policies.NewHosted(
		spacesStore, members, permsStore, managedspace.Disabled{},
		atgrp.NewStore(db, spacesStore), "did:web:host.example",
	)
	require.NoError(t, err)
	return &testManager{
		Manager: manager.NewManager(db, spacesStore, permsStore, members, publisher),
		lifecycle: spacepolicy.NewLifecycle(
			db,
			spacesStore,
			registry,
			perms.SpaceCleanup(permsStore),
		),
		db:     db,
		spaces: spacesStore,
		perms:  permsStore,
	}
}

func TestCreateSpace(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"my-group",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.Equal(t, "at:space/did:plc:org/network.habitat.group/my-group", uri.String())
}

func TestCreateSpace_AutoSkey(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.Contains(t, uri, "at:space/did:plc:org/network.habitat.group/")
}

func TestCreateSpace_Duplicate(t *testing.T) {
	s := newTestStore(t)

	_, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"dup",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	_, err = s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"dup",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.ErrorIs(t, err, spacepolicy.ErrSpaceAlreadyExists)
}

func TestAddMember_DuplicateIsIdempotent(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	err = s.AddMember(t.Context(), uri, alice)
	require.NoError(t, err)

	err = s.AddMember(t.Context(), uri, alice)
	require.NoError(t, err)
}

func TestAddMember_OwnerIsAlwaysMember(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	err = s.AddMember(t.Context(), uri, owner)
	require.NoError(t, err)
}

func TestAddMember_SpaceNotFound(t *testing.T) {
	s := newTestStore(t)

	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "nonexistent")
	err := s.AddMember(t.Context(), uri, alice)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

func TestRemoveMember(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	err = s.AddMember(t.Context(), uri, alice)
	require.NoError(t, err)

	err = s.RemoveMember(t.Context(), uri, alice)
	require.NoError(t, err)

	isMember, err := s.IsMember(t.Context(), orgID, uri, alice)
	require.NoError(t, err)
	require.False(t, isMember)
}

func TestRemoveMember_NotAMember(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	err = s.RemoveMember(t.Context(), uri, alice)
	require.NoError(t, err)
}

func TestRemoveMember_CanNotRemoveOrg(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	err = s.RemoveMember(t.Context(), uri, orgID)
	require.ErrorIs(t, err, manager.ErrCannotRemoveAuthority)
}

func TestRemoveMember_CanRemoveOwner(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	err = s.RemoveMember(t.Context(), uri, owner)
	require.NoError(t, err)
}

func TestRemoveMember_NonExistentSpace(t *testing.T) {
	s := newTestStore(t)

	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "nonexistent")
	err := s.RemoveMember(t.Context(), uri, alice)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

func TestDeleteSpace(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"to-delete",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	coll := syntax.NSID("network.habitat.note")
	_, _, err = s.spaces.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"r1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, _, err = s.spaces.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"r2",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
	)
	require.NoError(t, err)
	require.NoError(t, s.AddMember(t.Context(), uri, alice))

	err = s.DeleteSpace(t.Context(), uri)
	require.NoError(t, err)

	// the space itself, and the repos in it, are gone
	_, err = s.spaces.ListRepos(t.Context(), uri)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)

	// records should be gone
	records, err := s.spaces.ListRecords(t.Context(), uri, owner, nil)
	require.NoError(t, err)
	require.Len(t, records, 0)
}

func TestDeleteSpace_NonExistent(t *testing.T) {
	s := newTestStore(t)
	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "nonexistent")
	err := s.DeleteSpace(t.Context(), uri)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

// TestDeleteSpace_RemovesFGATuples pins the behavior that distinguishes
// Manager.DeleteSpace from the bare spaces.Store.DeleteSpace it wraps:
// cleaning up every FGA tuple the space accumulated. A leftover tuple would
// silently keep granting access to a space that no longer exists, and could
// collide with a future space created at the same URI.
func TestDeleteSpace_RemovesFGATuples(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"to-delete",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, s.AddMember(t.Context(), uri, alice))

	require.NoError(t, s.DeleteSpace(t.Context(), uri))

	recs, err := s.spaces.ListRecords(t.Context(), uri, orgID, nil)
	require.NoError(t, err)
	require.Len(t, recs, 0)
}

func TestDeleteSpaceTriggersNotify(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	fga, err := fgastore.NewMemory(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = fga.Close() })

	spacesStore := spaces_testutil.NewTestStore(
		t,
		spaces_testutil.WithDB(db),
		spaces_testutil.WithFGA(fga),
	)
	permsStore := perms.NewStore(db, spacesStore, fga, nil)
	s := buildManager(t, db, spacesStore, permsStore)

	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"doomed",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	require.NoError(t, s.DeleteSpace(t.Context(), uri))

	ok, err := spacesStore.CheckSpaceExists(t.Context(), uri)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestBackfillMembersCopiesRelationshipRoles(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(
		ctx, orgID, groupType, "backfill", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	// Members as recorded before the native list existed: roles only.
	_, err = s.perms.SetUserRelation(ctx, "did:plc:reader", uri, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	_, err = s.perms.SetUserRelation(ctx, "did:plc:writer", uri, habitat_syntax.SpaceRoleWriter)
	require.NoError(t, err)
	// One that already has an entry keeps it.
	require.NoError(t, s.PutMember(ctx, uri, "did:plc:kept", memberspace.Member{Read: true}))
	_, err = s.perms.SetUserRelation(ctx, "did:plc:kept", uri, habitat_syntax.SpaceRoleWriter)
	require.NoError(t, err)

	require.NoError(t, s.BackfillMembers(ctx))
	require.NoError(t, s.BackfillMembers(ctx), "backfill is repeatable")

	got := map[syntax.DID]memberspace.Member{}
	entries, err := s.ListMembers(ctx, uri)
	require.NoError(t, err)
	for _, e := range entries {
		got[e.DID] = e.Member
	}
	require.Equal(t, map[syntax.DID]memberspace.Member{
		"did:plc:reader": {Read: true},
		"did:plc:writer": {Read: true, Write: true},
		"did:plc:kept":   {Read: true},
	}, got)
}

// publishedMembers returns the member records published in the space, by DID.
func publishedMembers(
	t *testing.T,
	s *testManager,
	uri habitat_syntax.SpaceURI,
) map[string]map[string]any {
	t.Helper()
	collection := habitat_syntax.MemberspaceMemberCollection
	records, err := s.spaces.ListRecords(t.Context(), uri, uri.SpaceAuthority(), &collection)
	require.NoError(t, err)
	got := map[string]map[string]any{}
	for _, r := range records {
		got[string(r.Rkey)] = r.Value
	}
	return got
}

func TestPublishMembersMirrorsTheMemberList(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(ctx, orgID, groupType, "published", spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublishPolicy: true, PublishMembers: true,
	})
	require.NoError(t, err)

	policy := habitat_syntax.SpacePolicyCollection
	records, err := s.spaces.ListRecords(ctx, uri, uri.SpaceAuthority(), &policy)
	require.NoError(t, err)
	require.Len(t, records, 1, "the policy is published when the space is created")

	require.NoError(t, s.PutMember(ctx, uri, "did:plc:a", memberspace.Member{Read: true}))
	require.NoError(
		t,
		s.PutMember(ctx, uri, "did:plc:b", memberspace.Member{Read: true, Write: true}),
	)
	require.Len(t, publishedMembers(t, s, uri), 2)
	require.Equal(t, map[string]any{
		"$type": "com.atproto.memberspace.member", "read": true, "write": false,
	}, publishedMembers(t, s, uri)["did:plc:a"])

	require.NoError(
		t,
		s.PutMember(ctx, uri, "did:plc:a", memberspace.Member{Read: true, Write: true}),
	)
	require.Equal(t, map[string]any{
		"$type": "com.atproto.memberspace.member", "read": true, "write": true,
	}, publishedMembers(t, s, uri)["did:plc:a"])

	require.NoError(t, s.RemoveMember(ctx, uri, "did:plc:a"))
	require.NotContains(t, publishedMembers(t, s, uri), "did:plc:a")
}

func TestSetPolicyFollowsThePolicy(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(ctx, orgID, groupType, "toggle", spaces.Policy{
		Type: spaces.PolicyMemberSpace,
	})
	require.NoError(t, err)
	require.NoError(t, s.PutMember(ctx, uri, "did:plc:a", memberspace.Member{Read: true}))
	require.Empty(t, publishedMembers(t, s, uri), "nothing is published by default")

	require.NoError(t, s.lifecycle.SetPolicy(ctx, uri, spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublishMembers: true,
	}))
	require.Contains(t, publishedMembers(t, s, uri), "did:plc:a")

	require.NoError(t, s.lifecycle.SetPolicy(ctx, uri, spaces.Policy{
		Type: spaces.PolicyMemberSpace,
	}))
	require.Empty(t, publishedMembers(t, s, uri), "turning publishing off removes the records")

	// Leaving memberspace discards its member list and published records.
	require.NoError(t, s.lifecycle.SetPolicy(ctx, uri, spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublishMembers: true, PublishPolicy: true,
	}))
	require.NoError(t, s.lifecycle.SetPolicy(ctx, uri, spaces.Policy{
		Type: spaces.PolicyPersonalSpace,
	}))
	require.Empty(t, publishedMembers(t, s, uri))
	entries, err := s.ListMembers(ctx, uri)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestManagedspacePublishesItsPolicy(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(ctx, orgID, groupType, "managed", spaces.Policy{
		Type: spaces.PolicyManagedSpace, ManagingApp: "did:web:app.test#svc", PublishPolicy: true,
	})
	require.NoError(t, err)
	collection := habitat_syntax.SpacePolicyCollection
	records, err := s.spaces.ListRecords(ctx, uri, orgID, &collection)
	require.NoError(t, err)
	require.Len(t, records, 1, "publishPolicy publishes the policy record")

	require.NoError(t, s.DeleteSpace(ctx, uri))
}

func TestMemberLosingWriteLeavesTheWriterSet(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(ctx, orgID, groupType, "writers", spaces.Policy{
		Type: spaces.PolicyMemberSpace,
	})
	require.NoError(t, err)
	writer := syntax.DID("did:plc:writer")
	require.NoError(t, s.PutMember(ctx, uri, writer, memberspace.Member{Read: true, Write: true}))
	_, _, err = s.spaces.PutRecord(
		ctx, uri, writer, "network.habitat.note", "a",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "hi"}),
	)
	require.NoError(t, err)

	isWriter := func() bool {
		_, repos, err := s.spaces.ListWritersSince(ctx, uri, "")
		require.NoError(t, err)
		for _, r := range repos {
			if r.DID == writer && !r.Removed {
				return true
			}
		}
		return false
	}
	require.True(t, isWriter())
	require.NoError(t, s.PutMember(ctx, uri, writer, memberspace.Member{Read: true}))
	require.False(t, isWriter(), "dropping write removes the writer")

	require.NoError(t, s.PutMember(ctx, uri, writer, memberspace.Member{Read: true, Write: true}))
	_, _, err = s.spaces.PutRecord(
		ctx, uri, writer, "network.habitat.note", "b",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "again"}),
	)
	require.NoError(t, err)
	require.True(t, isWriter())
	require.NoError(t, s.RemoveMember(ctx, uri, writer))
	require.False(t, isWriter(), "removing the member removes the writer")
}

// failingRoles is a perms.Store that can't give fail a role.
type failingRoles struct {
	perms.Store
	fail syntax.DID
}

var errRoleRefused = errors.New("role refused")

func (f failingRoles) WithTx(tx *gorm.DB) perms.Store {
	return failingRoles{Store: f.Store.WithTx(tx), fail: f.fail}
}

func (f failingRoles) SetUserRelation(
	ctx context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) (habitat_syntax.SpaceRecordURI, error) {
	if did == f.fail {
		return "", errRoleRefused
	}
	return f.Store.SetUserRelation(ctx, did, space, role)
}

func TestPutMembersFailingEntryAppliesNoEntry(t *testing.T) {
	bob := syntax.DID("did:plc:bob")
	db := pear_testutil.NewPearDB(t)
	fga, err := fgastore.NewMemory(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = fga.Close() })
	spacesStore := spaces_testutil.NewTestStore(
		t, spaces_testutil.WithDB(db), spaces_testutil.WithFGA(fga),
	)
	roles := failingRoles{Store: perms.NewStore(db, spacesStore, fga, nil), fail: bob}
	s := buildManager(t, db, spacesStore, roles)
	uri, err := s.CreateSpace(t.Context(), orgID, groupType, "batch", spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublishMembers: true,
	})
	require.NoError(t, err)

	err = s.PutMembers(t.Context(), uri, []memberspace.Entry{
		{DID: alice, Member: memberspace.Member{Read: true, Write: true}},
		{DID: bob, Member: memberspace.Member{Read: true}},
	})
	require.ErrorIs(t, err, errRoleRefused)

	entries, err := s.ListMembers(t.Context(), uri)
	require.NoError(t, err)
	require.Empty(t, entries, "alice was not added")
	collection := habitat_syntax.MemberspaceMemberCollection
	published, err := spacesStore.ListRecords(t.Context(), uri, orgID, &collection)
	require.NoError(t, err)
	require.Empty(t, published, "no member record was published")
}

// TestWithTxRemovesMembersInTheCallersTransaction removes a writer inside a
// transaction the caller holds. The writer set is changed on that
// transaction too: on another connection it would wait on the caller's.
func TestWithTxRemovesMembersInTheCallersTransaction(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"g",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, s.AddMember(ctx, uri, alice))

	require.NoError(t, s.db.Transaction(func(tx *gorm.DB) error {
		return s.WithTx(tx).RemoveMembers(ctx, uri, []syntax.DID{alice})
	}))
	ok, err := s.IsMember(ctx, orgID, uri, alice)
	require.NoError(t, err)
	require.False(t, ok)
}

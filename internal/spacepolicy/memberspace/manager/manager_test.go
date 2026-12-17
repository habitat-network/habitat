package manager_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/access"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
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
	spaces    *spaces.Store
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
	spacesStore := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	return buildManager(t, db, spacesStore)
}

func buildManager(
	t *testing.T,
	db *gorm.DB,
	spacesStore *spaces.Store,
) *testManager {
	t.Helper()
	members := memberspace.NewStore(db, nil)
	publisher := memberspace.NewPublisher(spacesStore, members)
	queries := access.NewQueries(db)
	registry, _, err := policies.NewHosted(
		spacesStore, members,
		func(tx *gorm.DB) relationspace.AccessChecker { return queries.WithTx(tx) },
		managedspace.Disabled{},
		atgrp.NewStore(db, spacesStore), "did:web:host.example",
	)
	require.NoError(t, err)
	return &testManager{
		Manager:   manager.NewManager(db, spacesStore, members, publisher),
		lifecycle: spacepolicy.NewLifecycle(db, spacesStore, registry),
		spaces:    spacesStore,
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

// A deleted space keeps no records, so nothing it held grants access to a
// space created later at the same URI.
func TestDeleteSpaceRemovesItsRecords(t *testing.T) {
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
	spacesStore := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	s := buildManager(t, db, spacesStore)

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

func TestManagerPutMemberWritesNoRelationRecord(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(
		ctx, orgID, groupType, "members", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, s.PutMember(ctx, uri, alice, memberspace.Member{Read: true, Write: true}))

	collection := habitat_syntax.UserRelationCollection
	records, err := s.spaces.ListRecords(ctx, uri, orgID, &collection)
	require.NoError(t, err)
	require.Empty(t, records, "access comes from the member list")
}

func TestManagerIsMemberReadsMemberList(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(
		ctx, orgID, groupType, "members", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	isMember := func(did syntax.DID) bool {
		t.Helper()
		ok, err := s.IsMember(ctx, orgID, uri, did)
		require.NoError(t, err)
		return ok
	}
	require.True(t, isMember(orgID), "the authority")
	require.False(t, isMember(alice))
	require.NoError(t, s.PutMember(ctx, uri, alice, memberspace.Member{Write: true}))
	require.True(t, isMember(alice), "write alone")
	require.NoError(t, s.PutMember(ctx, uri, alice, memberspace.Member{}))
	require.False(t, isMember(alice), "listed without access")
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

var errRefused = errors.New("refused")

func TestPutMembersFailingEntryAppliesNoEntry(t *testing.T) {
	bob := syntax.DID("did:plc:bob")
	db := pear_testutil.NewPearDB(t)
	// Publishing bob's member record fails, after alice's entry was put.
	events := spaceevents.New(nil)
	events.RecordsWritten.Sync(
		func(_ context.Context, _ *gorm.DB, e spaceevents.RecordsWritten) error {
			for _, r := range e.Records {
				if r.Rkey == syntax.RecordKey(bob) {
					return errRefused
				}
			}
			return nil
		})
	spacesStore := spaces_testutil.NewTestStore(
		t, spaces_testutil.WithDB(db), spaces_testutil.WithEvents(events),
	)
	s := buildManager(t, db, spacesStore)
	uri, err := s.CreateSpace(t.Context(), orgID, groupType, "batch", spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublishMembers: true,
	})
	require.NoError(t, err)

	err = s.PutMembers(t.Context(), uri, []memberspace.Entry{
		{DID: alice, Member: memberspace.Member{Read: true, Write: true}},
		{DID: bob, Member: memberspace.Member{Read: true}},
	})
	require.ErrorIs(t, err, errRefused)

	entries, err := s.ListMembers(t.Context(), uri)
	require.NoError(t, err)
	require.Empty(t, entries, "alice was not added")
	collection := habitat_syntax.MemberspaceMemberCollection
	published, err := spacesStore.ListRecords(t.Context(), uri, orgID, &collection)
	require.NoError(t, err)
	require.Empty(t, published, "no member record was published")
}

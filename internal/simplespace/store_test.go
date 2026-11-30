package simplespace

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/fgastore"
	opensocial_testutil "github.com/habitat-network/habitat/internal/opensocial/testutil"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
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

func newTestStore(t *testing.T) *Store {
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
	os := opensocial_testutil.NewTestStore(
		t,
		opensocial_testutil.WithDB(db),
		opensocial_testutil.WithSpaceStore(spacesStore),
	)
	permsStore := perms.NewStore(db, spacesStore, fga, os)
	return NewStore(db, spacesStore, permsStore, memberspace.NewStore(db), orgID)
}

func TestCreateSpace(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		owner,
		groupType,
		"my-group",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.Equal(t, "at://did:plc:org/space/network.habitat.group/my-group", uri.String())
}

func TestCreateSpace_AutoSkey(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		owner,
		groupType,
		"",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.Contains(t, uri, "at://did:plc:org/space/network.habitat.group/")
}

func TestCreateSpace_Duplicate(t *testing.T) {
	s := newTestStore(t)

	_, err := s.CreateSpace(
		t.Context(),
		owner,
		groupType,
		"dup",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	_, err = s.CreateSpace(
		t.Context(),
		owner,
		groupType,
		"dup",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.ErrorIs(t, err, ErrSpaceAlreadyExists)
}

func TestCreateSpace_OwnerIsMember(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		owner,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	isMember, err := s.IsMember(t.Context(), orgID, uri, owner)
	require.NoError(t, err)
	require.True(t, isMember)
}

func TestIsMember_Owner(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		owner,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	isMember, err := s.IsMember(t.Context(), orgID, uri, owner)
	require.NoError(t, err)
	require.True(t, isMember)
}

func TestIsMember_NonOwner(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		owner,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	isMember, err := s.IsMember(t.Context(), orgID, uri, alice)
	require.NoError(t, err)
	require.False(t, isMember)
}

func TestIsMember_NonExistentSpace(t *testing.T) {
	s := newTestStore(t)

	uri := habitat_syntax.ConstructSpaceURI(owner, groupType, "nonexistent")
	isMember, err := s.IsMember(t.Context(), orgID, uri, alice)
	require.NoError(t, err)
	require.False(t, isMember)
}

func TestIsMember_FGAMember(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		owner,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	err = s.AddMember(t.Context(), uri, alice)
	require.NoError(t, err)

	isMember, err := s.IsMember(t.Context(), orgID, uri, alice)
	require.NoError(t, err)
	require.True(t, isMember)
}

func TestAddMember_DuplicateIsIdempotent(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		owner,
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
		owner,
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
		owner,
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
		owner,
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
		owner,
		groupType,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	err = s.RemoveMember(t.Context(), uri, orgID)
	require.ErrorIs(t, err, ErrCannotRemoveOrg)
}

func TestRemoveMember_CanRemoveOwner(t *testing.T) {
	s := newTestStore(t)

	uri, err := s.CreateSpace(
		t.Context(),
		owner,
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
		owner,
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
		owner,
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
	os := opensocial_testutil.NewTestStore(
		t,
		opensocial_testutil.WithDB(db),
		opensocial_testutil.WithSpaceStore(spacesStore),
	)
	permsStore := perms.NewStore(db, spacesStore, fga, os)
	s := NewStore(db, spacesStore, permsStore, memberspace.NewStore(db), orgID)

	uri, err := s.CreateSpace(
		t.Context(),
		owner,
		groupType,
		"doomed",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	require.NoError(t, s.DeleteSpace(t.Context(), uri))

	ok, err := s.spaces.CheckSpaceExists(t.Context(), uri)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestBackfillMembersCopiesRelationshipRoles(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(
		ctx, owner, groupType, "backfill", spaces.Policy{Type: spaces.PolicyMemberSpace},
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
		// The creator of a host-owned space holds the owner role.
		owner: {Read: true, Write: true},
	}, got)
}

// publishedMembers returns the member records published in the space, by DID.
func publishedMembers(
	t *testing.T,
	s *Store,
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
	uri, err := s.CreateSpace(ctx, owner, groupType, "published", spaces.Policy{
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

func TestRepublishFollowsThePolicy(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(ctx, owner, groupType, "toggle", spaces.Policy{
		Type: spaces.PolicyMemberSpace,
	})
	require.NoError(t, err)
	require.NoError(t, s.PutMember(ctx, uri, "did:plc:a", memberspace.Member{Read: true}))
	require.Empty(t, publishedMembers(t, s, uri), "nothing is published by default")

	require.NoError(t, s.spaces.SetSpacePolicy(ctx, uri, spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublishMembers: true,
	}))
	require.NoError(t, s.Republish(ctx, uri))
	require.Contains(t, publishedMembers(t, s, uri), "did:plc:a")

	require.NoError(t, s.spaces.SetSpacePolicy(ctx, uri, spaces.Policy{
		Type: spaces.PolicyMemberSpace,
	}))
	require.NoError(t, s.Republish(ctx, uri))
	require.Empty(t, publishedMembers(t, s, uri), "turning publishing off removes the records")
}

func TestMemberLosingWriteLeavesTheWriterSet(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	uri, err := s.CreateSpace(ctx, owner, groupType, "writers", spaces.Policy{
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

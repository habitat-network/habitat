package relationspace_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var readOnly = []habitat_syntax.Access{habitat_syntax.AccessRead}

func relations(
	t *testing.T,
	store *spaces.Store,
	space habitat_syntax.SpaceURI,
	collection syntax.NSID,
) []spaces.Record {
	t.Helper()
	records, err := store.ListRecords(t.Context(), space, space.SpaceAuthority(), &collection)
	require.NoError(t, err)
	return records
}

func TestPolicySetUserRelationWritesOneRecordPerSubject(t *testing.T) {
	store, _, space := newSpace(t)
	p := relationspace.New(noAccess, store)

	first, err := p.SetUserRelation(t.Context(), space, alice, readOnly)
	require.NoError(t, err)
	second, err := p.SetUserRelation(t.Context(), space, alice, writes)
	require.NoError(t, err)
	require.Equal(t, first, second, "the subject keeps one record")

	records := relations(t, store, space, habitat_syntax.UserRelationCollection)
	require.Len(t, records, 1)
	grant, ok := relationspace.ParseRelation(habitat_syntax.UserRelationCollection,
		records[0].Value)
	require.True(t, ok)
	require.ElementsMatch(t, writes, grant.Access)
}

func TestPolicySetUserRelationRefusesAccessNoRoleGrants(t *testing.T) {
	store, _, space := newSpace(t)
	_, err := relationspace.New(noAccess, store).SetUserRelation(t.Context(), space,
		alice, []habitat_syntax.Access{habitat_syntax.AccessCreate})
	require.ErrorIs(t, err, relationspace.ErrUnsupportedAccess)
}

func TestPolicySetSpaceRelationKeyedBySubjectAndSubjectAccess(t *testing.T) {
	store, _, space := newSpace(t)
	p := relationspace.New(noAccess, store)

	readers, err := p.SetSpaceRelation(
		t.Context(),
		space,
		team,
		habitat_syntax.AccessRead,
		readOnly,
	)
	require.NoError(t, err)
	again, err := p.SetSpaceRelation(t.Context(), space, team, habitat_syntax.AccessRead, writes)
	require.NoError(t, err)
	require.Equal(t, readers, again, "the same subject and subject access keep one record")
	writers, err := p.SetSpaceRelation(t.Context(), space, team, habitat_syntax.AccessCreate,
		readOnly)
	require.NoError(t, err)
	require.NotEqual(t, readers, writers)

	records := relations(t, store, space, habitat_syntax.SpaceRelationCollection)
	require.Len(t, records, 2)
	got := map[syntax.RecordKey][]habitat_syntax.Access{}
	for _, r := range records {
		grant, ok := relationspace.ParseRelation(habitat_syntax.SpaceRelationCollection, r.Value)
		require.True(t, ok)
		got[r.Rkey] = grant.Access
	}
	require.ElementsMatch(t, writes, got[readers.Rkey()])
	require.ElementsMatch(t, readOnly, got[writers.Rkey()])
}

func TestPolicyDeleteRelation(t *testing.T) {
	store, _, space := newSpace(t)
	p := relationspace.New(noAccess, store)
	uri, err := p.SetUserRelation(t.Context(), space, alice, readOnly)
	require.NoError(t, err)

	require.NoError(t, p.DeleteRelation(t.Context(), uri))
	require.Empty(t, relations(t, store, space, habitat_syntax.UserRelationCollection))
	require.ErrorIs(t, p.DeleteRelation(t.Context(), uri), relationspace.ErrRelationNotFound)

	other := habitat_syntax.ConstructSpaceRecordURI(space, owner, "com.example.note", "x")
	require.ErrorIs(t, p.DeleteRelation(t.Context(), other), relationspace.ErrRelationNotFound,
		"only relation records are relations")
}

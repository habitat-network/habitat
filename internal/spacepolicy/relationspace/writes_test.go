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

// A relation states exactly the access it grants, in the record's access
// list, in the order of [habitat_syntax.AllAccess].
func TestPolicySetRelationWritesAccessList(t *testing.T) {
	store, _, space := newSpace(t)
	p := relationspace.New(noAccess, store)
	_, err := p.SetUserRelation(t.Context(), space, alice,
		[]habitat_syntax.Access{habitat_syntax.AccessDelete, habitat_syntax.AccessCreate})
	require.NoError(t, err)
	_, err = p.SetSpaceRelation(t.Context(), space, team, habitat_syntax.AccessUpdate, readOnly)
	require.NoError(t, err)

	user := relations(t, store, space, habitat_syntax.UserRelationCollection)
	require.Len(t, user, 1)
	require.Equal(t, string(alice), user[0].Value["subject"])
	require.Equal(t, []any{"create", "delete"}, user[0].Value["access"])
	require.NotContains(t, user[0].Value, "relation")

	spaceRel := relations(t, store, space, habitat_syntax.SpaceRelationCollection)
	require.Len(t, spaceRel, 1)
	require.Equal(t, team.String(), spaceRel[0].Value["subject"])
	require.Equal(t, "update", spaceRel[0].Value["subjectAccess"])
	require.Equal(t, []any{"read"}, spaceRel[0].Value["access"])
	require.NotContains(t, spaceRel[0].Value, "subjectRole")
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

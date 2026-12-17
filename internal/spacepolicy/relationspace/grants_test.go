package relationspace_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const owner = syntax.DID("did:plc:owner")

// newSpace returns a store holding one relationspace space, its database and
// the space.
func newSpace(t *testing.T) (*spaces.Store, *gorm.DB, habitat_syntax.SpaceURI) {
	t.Helper()
	db := db_testutil.NewDB(t, spaces.Models())
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	uri, err := store.CreateSpace(t.Context(), owner, "com.example.docs", "self",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	return store, db, uri
}

func putRelation(
	t *testing.T,
	store *spaces.Store,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	value map[string]any,
) {
	t.Helper()
	_, _, err := store.PutRecord(t.Context(), space, repo, collection, rkey,
		spaces_testutil.MustMarshalRecord(t, value))
	require.NoError(t, err)
}

func grants(
	t *testing.T,
	registry *spacepolicy.Registry,
	space habitat_syntax.SpaceURI,
) []spacepolicy.Grant {
	t.Helper()
	cfg, err := registry.Parse([]byte(`{"$type":"network.habitat.relationspace.policy"}`))
	require.NoError(t, err)
	g, err := cfg.Grants(t.Context(), space)
	require.NoError(t, err)
	return g
}

func TestConfigGrants(t *testing.T) {
	store, _, space := newSpace(t)
	// Projecting grants checks no access, so the policy needs no checker.
	registry, err := spacepolicy.NewRegistry(relationspace.New(nil, store))
	require.NoError(t, err)

	putRelation(t, store, space, owner, habitat_syntax.UserRelationCollection, "a",
		map[string]any{"subject": string(alice), "access": []any{"read"}})
	putRelation(t, store, space, owner, habitat_syntax.SpaceRelationCollection, "t",
		map[string]any{
			"subject": team.String(), "subjectAccess": "read", "access": []any{"create"},
		})
	putRelation(t, store, space, owner, habitat_syntax.UserRelationCollection, "bad",
		map[string]any{"subject": "nobody", "access": []any{"read"}})
	// A relation record in anyone else's repo grants nothing.
	putRelation(t, store, space, alice, habitat_syntax.UserRelationCollection, "self",
		map[string]any{"subject": string(alice), "access": []any{"manage:delete"}})

	require.ElementsMatch(t, []spacepolicy.Grant{
		{
			Subject: spacepolicy.UserSubject{DID: alice},
			Access:  []habitat_syntax.Access{read},
		},
		{
			Subject: spacepolicy.SpaceSubject{Space: team, Access: read},
			Access:  []habitat_syntax.Access{create},
		},
	}, grants(t, registry, space))
}

func TestConfigGrantsReadsThroughTx(t *testing.T) {
	store, db, space := newSpace(t)
	registry, err := spacepolicy.NewRegistry(relationspace.New(noAccess, store))
	require.NoError(t, err)

	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		putRelation(t, store.WithTx(tx), space, owner, habitat_syntax.UserRelationCollection,
			"a", map[string]any{"subject": string(alice), "access": []any{"read"}})
		require.Len(t, grants(t, registry.WithTx(tx), space), 1, "seen in the transaction")
		require.Empty(t, grants(t, registry, space), "not seen outside it")
		return nil
	}))
	require.Len(t, grants(t, registry, space), 1, "seen once committed")
}

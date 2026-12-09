package migrations

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// A legacy group's spaces, its records in other spaces and the relations
// sharing spaces with its members are removed, the rest is left, and a second
// run finds nothing to do.
func TestDeleteLegacyGroups(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	// Without stores (as here) the migration has nothing to do.
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	// The migration ran while records were soft-deleted, and skips those.
	// The column has been dropped since (20261208061635).
	require.NoError(t, d.Exec(`ALTER TABLE space_records ADD COLUMN deleted_at datetime`).Error)

	fga, err := fgastore.NewMemory(ctx)
	require.NoError(t, err)
	store := spaces_testutil.NewTestStore(
		t,
		spaces_testutil.WithDB(d),
		spaces_testutil.WithFGA(fga),
	)
	permStore := perms.NewStore(d, store, fga, nil)
	mc := PearMigrationContext{
		DB:        d,
		Spaces:    store,
		Relations: func(tx *gorm.DB) Relations { return permStore.WithTx(tx) },
	}

	group := syntax.DID("did:plc:legacygroup")
	relationPolicy := spaces.Policy{Type: spaces.PolicyRelationSpace}
	legacy, err := store.CreateSpace(
		ctx,
		group,
		"community.opensocial.members",
		"self",
		relationPolicy,
	)
	require.NoError(t, err)
	about, err := store.CreateSpace(
		ctx,
		group,
		"community.opensocial.about",
		"self",
		relationPolicy,
	)
	require.NoError(t, err)
	_, _, err = store.PutRecord(ctx, legacy, group, "community.opensocial.membership",
		"did:plc:member", spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": "community.opensocial.membership", "roles": []any{"member"},
		}))
	require.NoError(t, err)

	docs, err := store.CreateSpace(ctx, group, "network.habitat.docs", "plans", relationPolicy)
	require.NoError(t, err)
	_, _, err = store.PutRecord(ctx, docs, group, "community.opensocial.access", "self",
		spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": "community.opensocial.access", "roles": []any{"member"},
		}))
	require.NoError(t, err)
	_, _, err = store.PutRecord(ctx, docs, group, "network.habitat.docs.markdown", "plan",
		spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": "network.habitat.docs.markdown", "content": "keep me",
		}))
	require.NoError(t, err)
	_, err = permStore.SetSpaceRoleRelation(
		ctx, legacy, habitat_syntax.SpaceRoleReader, docs, habitat_syntax.SpaceRoleReader,
	)
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, deleteLegacyGroups(ctx, mc))
	}

	for _, space := range []habitat_syntax.SpaceURI{legacy, about} {
		exists, err := store.CheckSpaceExists(ctx, space)
		require.NoError(t, err)
		require.False(t, exists, space)
	}
	_, err = store.GetRecord(ctx, docs, group, "community.opensocial.access", "self")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	_, err = store.GetRecord(ctx, docs, group, "network.habitat.docs.markdown", "plan")
	require.NoError(t, err)
	shared, err := permStore.CheckSpaceRelationHasSpaceRole(
		ctx, legacy, habitat_syntax.SpaceRoleReader, docs, habitat_syntax.SpaceRoleReader,
	)
	require.NoError(t, err)
	require.False(t, shared, "the legacy members no longer share the space")
}

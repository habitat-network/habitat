package migrations

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// A legacy group in pear's real schema gets its org.atgrp members space, with
// its membership, and a second run leaves it as it is.
func TestMigrateLegacyGroups(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	// Without stores (as here) the migration has nothing to do.
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))

	fga, err := fgastore.NewMemory(ctx)
	require.NoError(t, err)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	relations := perms.NewStore(d, store, fga, nil)
	mc := PearMigrationContext{
		DB:     d,
		Spaces: store,
		Relations: func(tx *gorm.DB) atgrp.SpaceRelations {
			return relations.WithTx(tx)
		},
	}

	group := syntax.DID("did:plc:legacygroup")
	member := syntax.DID("did:plc:member")
	legacy, err := store.CreateSpace(ctx, group, "community.opensocial.members", "self",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	_, _, err = store.PutRecord(ctx, legacy, group, "community.opensocial.membership",
		syntax.RecordKey(member), spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": "community.opensocial.membership", "roles": []any{"member"},
			"updatedAt": "2026-10-02T00:00:00Z",
		}))
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, migrateLegacyGroups(ctx, mc))
	}
	membership, err := atgrp.NewStore(d, store).GetMembership(ctx, group, member)
	require.NoError(t, err)
	require.Equal(t, []string{"member"}, membership.Roles)
	exists, err := store.CheckSpaceExists(ctx, habitat_syntax.ConstructSpaceURI(
		group, habitat_syntax.AtgrpMetaSpaceType, "self"))
	require.NoError(t, err)
	require.True(t, exists)
}

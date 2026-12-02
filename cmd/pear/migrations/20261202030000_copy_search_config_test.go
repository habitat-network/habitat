package migrations

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// A legacy org's search config is copied to its org.atgrp members space, and a
// second run leaves it as it is. An org with no org.atgrp members space is
// skipped.
func TestCopySearchConfig(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	mc := PearMigrationContext{DB: d, Spaces: store}

	migrated := syntax.DID("did:plc:migrated")
	unmigrated := syntax.DID("did:plc:unmigrated")
	for _, org := range []syntax.DID{migrated, unmigrated} {
		legacy, err := store.CreateSpace(ctx, org, legacyMembersSpaceType, "self",
			spaces.Policy{Type: spaces.PolicyMemberSpace})
		require.NoError(t, err)
		_, _, err = store.PutRecord(ctx, legacy, org, searchconfig.Collection,
			"com.example.post", spaces_testutil.MustMarshalRecord(t, map[string]any{
				"$type": searchconfig.Collection, "createdAt": "2026-10-02T00:00:00Z",
			}))
		require.NoError(t, err)
	}
	_, err := store.CreateSpace(ctx, migrated, habitat_syntax.AtgrpMembersSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, copySearchConfig(ctx, mc))
	}
	config := searchconfig.NewStore(store)
	got, err := config.List(ctx, migrated)
	require.NoError(t, err)
	require.Equal(t, []syntax.NSID{"com.example.post"}, got)
	got, err = config.List(ctx, unmigrated)
	require.NoError(t, err)
	require.Empty(t, got)
}

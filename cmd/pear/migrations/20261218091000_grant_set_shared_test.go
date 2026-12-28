package migrations

import (
	"context"
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// Members of a group may share their connections after the migration, unless
// the group restricted its member role: that one stays as it is.
func TestGrantSetSharedMigration(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	mc := PearMigrationContext{DB: d, Spaces: store}
	groups := atgrp.NewStore(d, store)

	const member = syntax.DID("did:plc:member")
	const setShared = "network.habitat.credential.setShared"
	// newGroup is a group whose member role held permissions before.
	newGroup := func(group syntax.DID, permissions ...string) {
		_, err := store.CreateSpace(ctx, group, atgrp.MembersSpaceType, "self",
			spaces.Policy{Type: spaces.PolicyRelationSpace})
		require.NoError(t, err)
		require.NoError(t, groups.Bootstrap(ctx, group, member))
		// Bootstrap made member an admin too, whose role would allow it all.
		_, _, err = store.PutRecord(ctx, atgrp.MembersSpace(group), group,
			atgrp.RoleCollection, atgrp.AdminRole,
			spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{
				DisplayName: "Admin", Permissions: []string{},
			}))
		require.NoError(t, err)
		_, _, err = store.PutRecord(ctx, atgrp.MembersSpace(group), group,
			atgrp.RoleCollection, atgrp.MemberRole,
			spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{
				DisplayName: "Member", Default: true, Permissions: permissions,
			}))
		require.NoError(t, err)
	}
	before := slices.DeleteFunc(
		slices.Concat(atgrp.MemberMethods, atgrp.RelationshipMethods),
		func(m string) bool { return m == setShared })
	const open, restricted = syntax.DID("did:plc:open"), syntax.DID("did:plc:restricted")
	newGroup(open, atgrp.RPCPermission(before...))
	newGroup(restricted, atgrp.RPCPermission("network.habitat.mcp.listServers"))

	upCtx := context.WithValue(ctx, pearMigrationContextKey{}, mc)
	for range 2 {
		sqlDB, err := d.DB()
		require.NoError(t, err)
		tx, err := sqlDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, upGrantSetShared(upCtx, tx))
		require.NoError(t, tx.Commit())
	}
	allows := func(group syntax.DID, method syntax.NSID) bool {
		allowed, err := groups.AllowsMethod(ctx, group, member, method)
		require.NoError(t, err)
		return allowed
	}
	require.True(t, allows(open, setShared))
	require.False(t, allows(restricted, setShared))
	require.False(t, allows(restricted, "network.habitat.credential.disconnect"))
	require.True(t, allows(restricted, "network.habitat.mcp.listServers"))
}

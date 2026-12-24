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

// A group whose roles were saved before the credential methods existed has
// them after the migration runs, and a second run changes nothing.
func TestGrantCredentialMethodsMigration(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	mc := PearMigrationContext{DB: d, Spaces: store}
	groups := atgrp.NewStore(d, store)

	const group, member = syntax.DID("did:plc:group"), syntax.DID("did:plc:member")
	_, err := store.CreateSpace(ctx, group, atgrp.MembersSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	require.NoError(t, groups.Bootstrap(ctx, group, member))

	// The roles as they were saved without the credential methods.
	added := []string{
		"network.habitat.credential.listProviders",
		"network.habitat.credential.listConnections",
		"network.habitat.credential.disconnect",
		"network.habitat.credential.listClients",
		"network.habitat.credential.deleteClient",
	}
	without := func(methods ...[]string) string {
		return atgrp.RPCPermission(slices.DeleteFunc(slices.Concat(methods...),
			func(m string) bool { return slices.Contains(added, m) })...)
	}
	for id, role := range map[string]atgrp_api.OrgAtgrpRole{
		atgrp.AdminRole: {DisplayName: "Admin", Permissions: []string{without(
			atgrp.ConfigureMethods, atgrp.MCPConfigureMethods,
			atgrp.MemberMethods, atgrp.RelationshipMethods)}},
		atgrp.MemberRole: {DisplayName: "Member", Default: true, Permissions: []string{without(
			atgrp.MemberMethods, atgrp.RelationshipMethods)}},
	} {
		_, _, err := store.PutRecord(ctx, atgrp.MembersSpace(group), group,
			atgrp.RoleCollection, syntax.RecordKey(id), spaces_testutil.MustMarshalRecord(t, role))
		require.NoError(t, err)
	}
	allowed, err := groups.AllowsMethod(
		ctx,
		group,
		member,
		"network.habitat.credential.listProviders",
	)
	require.NoError(t, err)
	require.False(t, allowed)

	for range 2 {
		tx, err := d.DB()
		require.NoError(t, err)
		sqlTx, err := tx.BeginTx(ctx, nil)
		require.NoError(t, err)
		upCtx := context.WithValue(ctx, pearMigrationContextKey{}, mc)
		require.NoError(t, upGrantCredentialMethods(upCtx, sqlTx))
		require.NoError(t, sqlTx.Commit())
	}
	for _, method := range added {
		allowed, err := groups.AllowsMethod(ctx, group, member, syntax.NSID(method))
		require.NoError(t, err)
		require.True(t, allowed, method)
	}
}

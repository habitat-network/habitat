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

// A group whose roles were saved before the app methods existed has them after
// the migration runs, admins those that configure and members the list, and a
// second run changes nothing.
func TestGrantAppMethodsMigration(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	mc := PearMigrationContext{DB: d, Spaces: store}
	groups := atgrp.NewStore(d, store)

	const group = syntax.DID("did:plc:group")
	const admin, plain = syntax.DID("did:plc:admin"), syntax.DID("did:plc:plain")
	_, err := store.CreateSpace(ctx, group, atgrp.MembersSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	require.NoError(t, groups.Bootstrap(ctx, group, admin))
	_, err = groups.CreateMembership(ctx, group, plain, []string{atgrp.MemberRole})
	require.NoError(t, err)

	const list = "network.habitat.app.listInstallations"
	configure := []string{
		"network.habitat.app.install",
		"network.habitat.app.setInstallationPaused",
		"network.habitat.app.removeInstallation",
	}
	added := append([]string{list}, configure...)
	// The roles as they were saved without the app methods.
	without := func(methods ...[]string) string {
		return atgrp.RPCPermission(slices.DeleteFunc(slices.Concat(methods...),
			func(m string) bool { return slices.Contains(added, m) })...)
	}
	for id, role := range map[string]atgrp_api.OrgAtgrpRole{
		atgrp.AdminRole: {DisplayName: "Admin", Permissions: []string{
			without(atgrp.ConfigureMethods, atgrp.MCPConfigureMethods),
			without(atgrp.MemberMethods, atgrp.RelationshipMethods),
		}},
		atgrp.MemberRole: {DisplayName: "Member", Default: true, Permissions: []string{
			without(atgrp.MemberMethods, atgrp.RelationshipMethods),
		}},
	} {
		_, _, err := store.PutRecord(ctx, atgrp.MembersSpace(group), group,
			atgrp.RoleCollection, syntax.RecordKey(id), spaces_testutil.MustMarshalRecord(t, role))
		require.NoError(t, err)
	}
	allows := func(actor syntax.DID, method string) bool {
		t.Helper()
		allowed, err := groups.AllowsMethod(ctx, group, actor, syntax.NSID(method))
		require.NoError(t, err)
		return allowed
	}
	for _, method := range added {
		require.False(t, allows(admin, method), method)
	}

	roles := func() []spaces.Record {
		t.Helper()
		collection := syntax.NSID(atgrp.RoleCollection)
		records, err := store.ListRecords(ctx, atgrp.MembersSpace(group), group, &collection)
		require.NoError(t, err)
		return records
	}
	run := func() {
		t.Helper()
		db, err := d.DB()
		require.NoError(t, err)
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		upCtx := context.WithValue(ctx, pearMigrationContextKey{}, mc)
		require.NoError(t, upGrantAppMethods(upCtx, tx))
		require.NoError(t, tx.Commit())
	}
	run()
	require.True(t, allows(plain, list))
	require.True(t, allows(admin, list))
	for _, method := range configure {
		require.True(t, allows(admin, method), method)
		require.False(t, allows(plain, method), method)
	}
	granted := roles()
	run()
	require.Equal(t, granted, roles())
}

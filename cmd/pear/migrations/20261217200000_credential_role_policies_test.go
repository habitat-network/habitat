package migrations

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// Every group whose admin role has no credential policy is given the admin
// policy, a group's own choice is kept, and a second run changes nothing.
func TestCredentialRolePoliciesMigration(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	mc := PearMigrationContext{DB: d, Spaces: store}
	groups := atgrp.NewStore(d, store)

	const old, chosen = syntax.DID("did:plc:old"), syntax.DID("did:plc:chosen")
	for _, group := range []syntax.DID{old, chosen} {
		_, err := store.CreateSpace(ctx, group, atgrp.MembersSpaceType, "self",
			spaces.Policy{Type: spaces.PolicyRelationSpace})
		require.NoError(t, err)
		// An admin role, as groups were created before role policies.
		_, _, err = store.PutRecord(
			ctx, atgrp.MembersSpace(group), group, atgrp.RoleCollection, atgrp.AdminRole,
			spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{DisplayName: "Admin"}),
		)
		require.NoError(t, err)
	}
	require.NoError(t, groups.PutCredentialRolePolicy(ctx, chosen, atgrp.AdminRole, []string{}))

	for range 2 {
		require.NoError(t, grantBuiltinMethods(ctx, mc))
	}
	policies, err := groups.ListCredentialRolePolicies(ctx, old)
	require.NoError(t, err)
	require.Equal(t, []string{atgrp.AdminCredentialPolicy}, policies[atgrp.AdminRole])
	policies, err = groups.ListCredentialRolePolicies(ctx, chosen)
	require.NoError(t, err)
	require.Empty(t, policies[atgrp.AdminRole])
}

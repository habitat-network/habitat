package migrations

import (
	"encoding/json"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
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
	// A group that chose to give its admin role no credentials.
	_, _, err := store.PutRecord(
		ctx, atgrp.MembersSpace(chosen), chosen, atgrp.CredentialRolePolicyCollection,
		atgrp.AdminRole,
		spaces_testutil.MustMarshalRecord(t, habitat.NetworkHabitatCredentialRolePolicy{
			Permissions: []string{},
		}),
	)
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, grantBuiltinMethods(ctx, mc))
	}
	require.Equal(t, []string{atgrp.AdminCredentialPolicy}, adminPolicy(t, store, old))
	require.Empty(t, adminPolicy(t, store, chosen))
}

// adminPolicy returns the permissions of group's admin role policy.
func adminPolicy(t *testing.T, store *spaces.Store, group syntax.DID) []string {
	t.Helper()
	record, err := store.GetRecord(t.Context(), atgrp.MembersSpace(group), group,
		atgrp.CredentialRolePolicyCollection, atgrp.AdminRole)
	require.NoError(t, err)
	raw, err := json.Marshal(record.Value)
	require.NoError(t, err)
	var policy habitat.NetworkHabitatCredentialRolePolicy
	require.NoError(t, json.Unmarshal(raw, &policy))
	return policy.Permissions
}

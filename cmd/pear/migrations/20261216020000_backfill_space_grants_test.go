package migrations

import (
	"fmt"
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/access"
	"github.com/habitat-network/habitat/internal/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Spaces made before the access tables existed get their grants, and a second
// run changes nothing.
func TestBackfillSpaceGrants(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	// The store announces to no one, as before the projector was wired.
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	projector := newProjector(t, d, store)

	const owner, reader = syntax.DID("did:plc:owner"), syntax.DID("did:plc:reader")
	space, err := store.CreateSpace(ctx, owner, "com.example.docs", "a",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	_, _, err = store.PutRecord(ctx, space, owner, habitat_syntax.UserRelationCollection, "r",
		spaces_testutil.MustMarshalRecord(t, map[string]any{
			"subject": string(reader), "access": []any{"read"},
		}))
	require.NoError(t, err)
	require.Empty(t, grantRows(t, d))

	mc := PearMigrationContext{DB: d, Spaces: store, Access: projector}
	for range 2 {
		require.NoError(t, backfillSpaceGrants(ctx, mc))
	}
	require.Equal(t, []string{
		"* did:plc:owner",
		"read did:plc:reader",
	}, grantRows(t, d))
}

// newProjector builds the access projector over d and store, as pear does.
func newProjector(t *testing.T, d *gorm.DB, store *spaces.Store) *access.Projector {
	t.Helper()
	return newProjectorWithEvents(t, d, store, nil)
}

// newProjectorWithEvents is [newProjector] listening on events once its
// Listen is called.
func newProjectorWithEvents(
	t *testing.T,
	d *gorm.DB,
	store *spaces.Store,
	events *spaceevents.Dispatcher,
) *access.Projector {
	t.Helper()
	groups := atgrp.NewStore(d, store)
	registry, err := policies.NewRegistry(policies.Deps{
		Spaces:      store,
		Members:     memberspace.NewStore(d, nil),
		MemberHooks: spacepolicy.NoHooks{},
		Managing:    managedspace.Disabled{},
		Groups:      groups,
	})
	require.NoError(t, err)
	return access.NewProjector(store, registry,
		func(tx *gorm.DB) access.GroupRoles { return groups.WithTx(tx) }, events)
}

func grantRows(t *testing.T, d *gorm.DB) []string {
	t.Helper()
	var rows []struct{ Access, Subject string }
	require.NoError(t, d.Table("space_grants").Select("access, subject").Find(&rows).Error)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s %s", r.Access, r.Subject))
	}
	slices.Sort(out)
	return out
}

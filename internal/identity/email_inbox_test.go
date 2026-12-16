package identity

import (
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// Wired as pear wires it (see services.New in internal/pear/services): the inbox is a real
// space under the real inbox policy, created in the transaction that mints.
func TestEmailResolverMintsARealInbox(t *testing.T) {
	ctx := t.Context()
	db := pear_testutil.NewPearDB(t)
	fga, err := fgastore.NewMemory(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = fga.Close() })
	store := spaces_testutil.NewTestStore(
		t, spaces_testutil.WithDB(db), spaces_testutil.WithFGA(fga),
	)
	permStore := perms.NewStore(db, store, fga, nil)
	registry, _, err := policies.NewHosted(
		store, memberspace.NewStore(db, nil), permStore, managedspace.Disabled{},
		atgrp.NewStore(db, store), "did:web:host.example",
	)
	require.NoError(t, err)
	lifecycle := spacepolicy.NewLifecycle(db, store, registry, perms.SpaceCleanup(permStore))
	h, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	emailStore, err := emaildomain.NewStore(db)
	require.NoError(t, err)
	resolver := NewEmailResolver(db, emailStore, h)
	resolver.Spaces = func(tx *gorm.DB) SpaceCreator { return lifecycle.WithTx(tx) }

	ident, err := resolver.ResolveEmailIdentity(ctx, "alice@gmail.com")
	require.NoError(t, err)
	policy, err := store.GetSpacePolicy(ctx, atgrp.InboxSpace(ident.DID))
	require.NoError(t, err)
	require.True(t, atgrp.IsInboxPolicy(policy))

	// A mint that fails after its inbox was created leaves neither behind.
	failing := errors.New("after inbox")
	var bob syntax.DID
	resolver.Spaces = func(tx *gorm.DB) SpaceCreator {
		return spaceCreatorFunc(func(
			did syntax.DID, typ syntax.NSID, policy spaces.Policy,
		) error {
			bob = did
			_, err := lifecycle.WithTx(tx).Create(ctx, did, typ, "self", policy)
			require.NoError(t, err)
			return failing
		})
	}
	_, err = resolver.ResolveEmailIdentity(ctx, "bob@gmail.com")
	require.ErrorIs(t, err, failing)
	_, err = store.GetSpacePolicy(ctx, atgrp.InboxSpace(bob))
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
	_, ok, err := emailStore.GetDID(ctx, "bob@gmail.com")
	require.NoError(t, err)
	require.False(t, ok)
}

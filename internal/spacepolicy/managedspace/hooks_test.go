package managedspace_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestHooksPublishThePolicyRecordOnRequest(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	policy := managedspace.New(&fakeChecker{}, store)
	ctx := t.Context()
	collection := habitat_syntax.SpacePolicyCollection

	published := func(uri habitat_syntax.SpaceURI) int {
		t.Helper()
		records, err := store.ListRecords(ctx, uri, authority, &collection)
		require.NoError(t, err)
		return len(records)
	}
	apply := func(uri habitat_syntax.SpaceURI, raw string) {
		t.Helper()
		cfg, err := policy.Parse([]byte(raw))
		require.NoError(t, err)
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			return policy.Apply(ctx, tx, uri, cfg)
		}))
	}

	quiet, err := store.CreateSpace(ctx, authority, "com.example.news", "quiet", spaces.Policy{
		Type: spaces.PolicyManagedSpace, ManagingApp: "did:web:app.test#news",
	})
	require.NoError(t, err)
	apply(quiet, policyJSON)
	require.Zero(t, published(quiet), "nothing is published by default")

	loud, err := store.CreateSpace(ctx, authority, "com.example.news", "loud", spaces.Policy{
		Type: spaces.PolicyManagedSpace, ManagingApp: "did:web:app.test#news", PublishPolicy: true,
	})
	require.NoError(t, err)
	apply(loud, policyJSON)
	require.Equal(t, 1, published(loud))

	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		return policy.Discard(ctx, tx, loud)
	}))
	require.Zero(t, published(loud))
}

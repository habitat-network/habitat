package spacepolicy_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// recorder logs each hook a policy runs.
type recorder struct{ calls *[]string }

func (r recorder) Apply(
	_ context.Context, _ *gorm.DB, _ habitat_syntax.SpaceURI, cfg spacepolicy.Config,
) error {
	*r.calls = append(*r.calls, "apply "+cfg.Type().String())
	return nil
}

func (r recorder) Discard(_ context.Context, _ *gorm.DB, _ habitat_syntax.SpaceURI) error {
	*r.calls = append(*r.calls, "discard")
	return nil
}

// stateful is a policy whose hooks are recorded.
type stateful struct {
	allowPolicy
	recorder
}

func (s stateful) Apply(
	ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI, cfg spacepolicy.Config,
) error {
	return s.recorder.Apply(ctx, tx, uri, cfg)
}

func (s stateful) Discard(ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI) error {
	return s.recorder.Discard(ctx, tx, uri)
}

func newLifecycle(t *testing.T, calls *[]string) (*spacepolicy.Lifecycle, *spaces.Store) {
	t.Helper()
	db := pear_testutil.NewPearDB(t)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	other := syntax.NSID(spaces.PolicyRelationSpace)
	first := syntax.NSID(spaces.PolicyPersonalSpace)
	registry, err := spacepolicy.NewRegistry(
		stateful{allowPolicy{typ: first}, recorder{calls}},
		stateful{allowPolicy{typ: other}, recorder{calls}},
	)
	require.NoError(t, err)
	cleanup := func(context.Context, *gorm.DB, habitat_syntax.SpaceURI) error {
		*calls = append(*calls, "cleanup")
		return nil
	}
	return spacepolicy.NewLifecycle(db, store, registry, cleanup), store
}

func policy(typ string) spaces.Policy { return spaces.Policy{Type: typ} }

func TestLifecycleRunsThePolicysHooks(t *testing.T) {
	var calls []string
	lifecycle, store := newLifecycle(t, &calls)
	ctx := t.Context()

	uri, err := lifecycle.Create(
		ctx,
		authority,
		"com.example.space",
		"s",
		policy(spaces.PolicyPersonalSpace),
	)
	require.NoError(t, err)
	stored, err := store.GetSpacePolicy(ctx, uri)
	require.NoError(t, err)
	require.Equal(t, spaces.PolicyPersonalSpace, stored.Type)
	require.Equal(t, []string{"apply " + spaces.PolicyPersonalSpace}, calls)

	calls = nil
	require.NoError(t, lifecycle.SetPolicy(ctx, uri, policy(spaces.PolicyPersonalSpace)))
	require.Equal(
		t,
		[]string{"apply " + spaces.PolicyPersonalSpace},
		calls,
		"same type only applies",
	)

	calls = nil
	require.NoError(t, lifecycle.SetPolicy(ctx, uri, policy(spaces.PolicyRelationSpace)))
	require.Equal(t, []string{"discard", "apply " + spaces.PolicyRelationSpace}, calls,
		"the old policy discards before the new one applies")

	calls = nil
	require.NoError(t, lifecycle.Delete(ctx, uri))
	require.Equal(t, []string{"discard", "cleanup"}, calls)
	exists, err := store.CheckSpaceExists(ctx, uri)
	require.NoError(t, err)
	require.False(t, exists)
}

func TestLifecycleRejectsWhatItCannotRun(t *testing.T) {
	var calls []string
	lifecycle, _ := newLifecycle(t, &calls)
	ctx := t.Context()

	_, err := lifecycle.Create(ctx, authority, "com.example.space", "s", policy("com.example.nope"))
	require.ErrorIs(t, err, spaces.ErrUnsupportedPolicy)

	uri, err := lifecycle.Create(
		ctx,
		authority,
		"com.example.space",
		"s",
		policy(spaces.PolicyPersonalSpace),
	)
	require.NoError(t, err)
	_, err = lifecycle.Create(
		ctx,
		authority,
		"com.example.space",
		"s",
		policy(spaces.PolicyPersonalSpace),
	)
	require.ErrorIs(t, err, spacepolicy.ErrSpaceAlreadyExists)

	require.ErrorIs(t, lifecycle.SetPolicy(ctx, uri, policy("com.example.nope")),
		spaces.ErrUnsupportedPolicy)
	missing := habitat_syntax.ConstructSpaceURI(authority, "com.example.space", "missing")
	require.ErrorIs(t, lifecycle.SetPolicy(ctx, missing, policy(spaces.PolicyPersonalSpace)),
		spaces.ErrSpaceNotFound)
	require.ErrorIs(t, lifecycle.Delete(ctx, missing), spaces.ErrSpaceNotFound)
}

func TestLifecycleCreateFailsWhenAHookFails(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	registry, err := spacepolicy.NewRegistry(
		failing{allowPolicy{typ: syntax.NSID(spaces.PolicyPersonalSpace)}},
	)
	require.NoError(t, err)
	lifecycle := spacepolicy.NewLifecycle(db, store, registry, nil)

	uri, err := lifecycle.Create(
		t.Context(), authority, "com.example.space", "s", policy(spaces.PolicyPersonalSpace))
	require.Error(t, err)
	require.Empty(t, uri)
	spaceURI := habitat_syntax.ConstructSpaceURI(authority, "com.example.space", "s")
	exists, err := store.CheckSpaceExists(t.Context(), spaceURI)
	require.NoError(t, err)
	require.False(t, exists, "the space is rolled back with the hook")
}

type failing struct{ allowPolicy }

func (failing) Apply(
	context.Context, *gorm.DB, habitat_syntax.SpaceURI, spacepolicy.Config,
) error {
	return errors.New("boom")
}

func TestSyncPolicyRecordPublishesAndUnpublishes(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	ctx := t.Context()
	uri, err := store.CreateSpace(
		ctx, authority, "com.example.space", "s", policy(spaces.PolicyPersonalSpace))
	require.NoError(t, err)
	cfg, err := allowPolicy{typ: syntax.NSID(spaces.PolicyPersonalSpace)}.
		Parse([]byte(`{"$type":"` + spaces.PolicyPersonalSpace + `"}`))
	require.NoError(t, err)
	collection := habitat_syntax.SpacePolicyCollection
	count := func() int {
		records, err := store.ListRecords(ctx, uri, authority, &collection)
		require.NoError(t, err)
		return len(records)
	}

	require.NoError(t, spacepolicy.SyncPolicyRecord(ctx, store, uri, cfg, true))
	require.Equal(t, 1, count())
	require.NoError(t, spacepolicy.SyncPolicyRecord(ctx, store, uri, cfg, false))
	require.Zero(t, count())
	require.NoError(t, spacepolicy.SyncPolicyRecord(ctx, store, uri, cfg, false),
		"removing a record that isn't there is not an error")
}

func TestLifecycleWithTxJoinsTheCallersTransaction(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	registry, err := spacepolicy.NewRegistry(
		allowPolicy{typ: syntax.NSID(spaces.PolicyPersonalSpace)},
	)
	require.NoError(t, err)
	lifecycle := spacepolicy.NewLifecycle(db, store, registry, nil)
	ctx := t.Context()
	errRollback := errors.New("roll back")

	err = db.Transaction(func(tx *gorm.DB) error {
		_, err := lifecycle.WithTx(tx).Create(
			ctx, authority, "com.example.space", "s", policy(spaces.PolicyPersonalSpace))
		require.NoError(t, err)
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	uri := habitat_syntax.ConstructSpaceURI(authority, "com.example.space", "s")
	exists, err := store.CheckSpaceExists(ctx, uri)
	require.NoError(t, err)
	require.False(t, exists, "the space is rolled back with the caller's transaction")
}

func TestLifecycleReplaceBridgeKind(t *testing.T) {
	var calls []string
	lifecycle, store := newLifecycle(t, &calls)
	ctx := t.Context()
	const bridged = syntax.NSID("network.habitat.bridge.fake.channel")
	uri, err := lifecycle.Create(ctx, authority, bridged, "s", policy(spaces.PolicyPersonalSpace))
	require.NoError(t, err)
	group := spaces.Policy{
		Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: "member", Read: true}},
	}
	require.NoError(t, spaces.ReplaceBridgeSpacePolicy(ctx, store, uri, group))
	published := func() bool {
		t.Helper()
		_, err := store.GetRecord(ctx, uri, authority, habitat_syntax.SpacePolicyCollection, "self")
		if errors.Is(err, spaces.ErrRecordNotFound) {
			return false
		}
		require.NoError(t, err)
		return true
	}
	require.True(t, published())
	stored := func() spaces.Policy {
		t.Helper()
		p, err := store.GetSpacePolicy(ctx, uri)
		require.NoError(t, err)
		return p
	}

	// Refused: a group policy (the group store moves a space there), an
	// unregistered kind, and a space that is not bridged. Nothing changes.
	calls = nil
	require.ErrorIs(t, lifecycle.ReplaceBridgeKind(ctx, uri, group), spaces.ErrUnsupportedPolicy)
	require.ErrorIs(t, lifecycle.ReplaceBridgeKind(ctx, uri, policy(spaces.PolicyMemberSpace)),
		spaces.ErrUnsupportedPolicy)
	other, err := lifecycle.Create(
		ctx, authority, "com.example.space", "o", policy(spaces.PolicyPersonalSpace))
	require.NoError(t, err)
	calls = nil
	require.ErrorIs(t, lifecycle.ReplaceBridgeKind(ctx, other, policy(spaces.PolicyRelationSpace)),
		spaces.ErrUnsupportedPolicy)
	require.Empty(t, calls)
	require.Equal(t, spaces.PolicyAtgrp, stored().Type)
	require.True(t, published())

	// A group policy has no hooks, so its published record would outlive it:
	// the move deletes it before the new kind applies.
	require.NoError(t, lifecycle.ReplaceBridgeKind(ctx, uri, policy(spaces.PolicyPersonalSpace)))
	require.Equal(t, policy(spaces.PolicyPersonalSpace), stored())
	require.False(t, published())
	require.Equal(t, []string{"apply " + spaces.PolicyPersonalSpace}, calls)

	// Between two other kinds, the old one discards first.
	calls = nil
	require.NoError(t, lifecycle.ReplaceBridgeKind(ctx, uri, policy(spaces.PolicyRelationSpace)))
	require.Equal(t, []string{"discard", "apply " + spaces.PolicyRelationSpace}, calls)
	require.Equal(t, policy(spaces.PolicyRelationSpace), stored())
}

func TestLifecycleDiscardBridgeKind(t *testing.T) {
	var calls []string
	lifecycle, store := newLifecycle(t, &calls)
	ctx := t.Context()
	uri, err := lifecycle.Create(ctx, authority, "network.habitat.bridge.fake.channel", "s",
		policy(spaces.PolicyRelationSpace))
	require.NoError(t, err)
	other, err := lifecycle.Create(
		ctx, authority, "com.example.space", "o", policy(spaces.PolicyRelationSpace))
	require.NoError(t, err)
	calls = nil

	require.ErrorIs(t, lifecycle.DiscardBridgeKind(ctx, other), spaces.ErrUnsupportedPolicy)
	require.Empty(t, calls)
	require.NoError(t, lifecycle.DiscardBridgeKind(ctx, uri))
	require.Equal(t, []string{"discard"}, calls)
	p, err := store.GetSpacePolicy(ctx, uri)
	require.NoError(t, err)
	require.Equal(t, policy(spaces.PolicyRelationSpace), p, "the policy itself stays")
	missing := habitat_syntax.ConstructSpaceURI(
		authority, "network.habitat.bridge.fake.channel", "missing")
	require.ErrorIs(t, lifecycle.DiscardBridgeKind(ctx, missing), spaces.ErrSpaceNotFound)
}

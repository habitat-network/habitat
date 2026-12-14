package bridge_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
)

func emailOf(p bridgetest.Person) bridge.Principal {
	return bridge.Principal{Kind: bridge.PrincipalEmail, Value: string(p.Email)}
}

// resolve returns the member p names, failing the test when p is not one.
func resolve(t *testing.T, k *bridge.Kit, p bridgetest.Person) bridge.Member {
	t.Helper()
	m, ok, err := k.Identity().Resolve(t.Context(), emailOf(p))
	require.NoError(t, err)
	require.True(t, ok, "%s should resolve", p.Email)
	return m
}

func TestResolveMember(t *testing.T) {
	env := bridgetest.NewEnv(t)
	m := resolve(t, env.Kit(), env.Ana)
	require.Equal(t, env.Ana.DID, m.DID())
}

func TestResolveNonMemberIsFalse(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	// Dee's email maps to a DID, but Dee is not in the group.
	_, ok, err := k.Identity().Resolve(t.Context(), emailOf(env.Dee))
	require.NoError(t, err)
	require.False(t, ok)
}

func TestResolveFalseCases(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	for name, p := range map[string]bridge.Principal{
		"unknown email": {Kind: bridge.PrincipalEmail, Value: "nobody@acme.test"},
		"account":       {Kind: bridge.PrincipalAccount, Source: "fake", Value: "U123"},
		"unknown kind":  {Kind: "phone", Value: "555"},
	} {
		t.Run(name, func(t *testing.T) {
			_, ok, err := k.Identity().Resolve(t.Context(), p)
			require.NoError(t, err)
			require.False(t, ok)
		})
	}
}

func TestResolveIgnoresEmailCase(t *testing.T) {
	env := bridgetest.NewEnv(t)
	_, ok, err := env.Kit().Identity().Resolve(t.Context(),
		bridge.Principal{Kind: bridge.PrincipalEmail, Value: "Ana@ACME.test"})
	require.NoError(t, err)
	require.True(t, ok)
}

func TestResolveAfterLeaveIsFalse(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	resolve(t, k, env.Ana)
	env.RemoveMember(env.Ana.DID)
	_, ok, err := k.Identity().Resolve(t.Context(), emailOf(env.Ana))
	require.NoError(t, err)
	require.False(t, ok)
}

func TestWatchAndUnwatch(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	p := bridge.Principal{Kind: bridge.PrincipalAccount, Source: "fake", Value: "U123"}
	watches := func() []bridge.Watch {
		var rows []bridge.Watch
		require.NoError(t, env.DB.Order("principal, tag").Find(&rows).Error)
		return rows
	}

	require.NoError(t, k.Identity().Watch(ctx, p, "channel-a"))
	require.NoError(t, k.Identity().Watch(ctx, p, "channel-a"), "watching twice is fine")
	require.NoError(t, k.Identity().Watch(ctx, p, "channel-b"))
	require.Equal(t, []bridge.Watch{
		{Connection: env.Conn.ID, Principal: p.String(), Tag: "channel-a"},
		{Connection: env.Conn.ID, Principal: p.String(), Tag: "channel-b"},
	}, watches())

	require.NoError(t, k.Identity().Unwatch(ctx, p, "channel-a"))
	require.NoError(t, k.Identity().Unwatch(ctx, p, "channel-a"), "unwatching twice is fine")
	require.Len(t, watches(), 1)
}

func TestWatchIsFenced(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	p := bridge.Principal{Kind: bridge.PrincipalEmail, Value: "x@acme.test"}
	require.NoError(t, k.Identity().Watch(t.Context(), p, "t"))
	before := env.Snapshot()
	env.CloseFence()
	require.ErrorIs(t, k.Identity().Watch(t.Context(), p, "u"), bridge.ErrFenced)
	require.ErrorIs(t, k.Identity().Unwatch(t.Context(), p, "t"), bridge.ErrFenced)
	require.Equal(t, before, env.Snapshot())
}

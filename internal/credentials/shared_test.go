package credentials_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
)

const shareable = credentials.ProviderID("share.example")

// newSharingStore is a store whose registry holds the fake provider, which
// cannot be shared, and a Shareable sibling, share.example.
func newSharingStore(t *testing.T, m members) *credentials.Store {
	t.Helper()
	p := credtest.NewFake(shareable, "api.share.example").Provider()
	p.Shareable = true
	reg, err := credentials.NewRegistry(
		credtest.NewFake("fake.example", "api.example.com").Provider(), p)
	require.NoError(t, err)
	return newStoreWithRegistry(t, reg, credentials.WithMembership(m))
}

// sharedConn is alice's shareable connection, shared through ConnectWithForm.
func sharedConn(t *testing.T, s *credentials.Store) credentials.Connection {
	t.Helper()
	conn, err := s.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: orgA, Member: alice, Provider: shareable, Name: "mine", Actor: alice, Shared: true,
	}, map[string]string{"token": "t"})
	require.NoError(t, err)
	require.True(t, conn.Shared)
	return conn
}

// allowAll is a Permit that allows everything.
var allowAll = permitFunc(func(
	_ context.Context, _ credentials.ProviderID, _ credentials.ConnectionID, _ credentials.Action,
) (bool, error) {
	return true, nil
})

func externalUse(id credentials.ConnectionID) credentials.Use {
	u := use(orgA, id, externalApp)
	u.Actor = bob
	u.Permit = allowAll
	return u
}

func TestSharedConnectionExternalProxyOnly(t *testing.T) {
	s := newSharingStore(t, members{alice: true, bob: true})
	conn := sharedConn(t, s)
	u := externalUse(conn.ID)

	got, err := s.Authorize(t.Context(), u, credentials.ActionProxy)
	require.NoError(t, err)
	require.Equal(t, conn.ID, got)

	requireDenied(t, s, u, credentials.ActionToken, "shared_proxy_only")
	requireDenied(t, s, u, credentials.ActionVerify, "shared_proxy_only")

	// Without an org session's permit, a shared connection is not usable.
	u.Permit = nil
	requireDenied(t, s, u, credentials.ActionProxy, "permit_required")
}

func TestSharedConnectionStillNeedsThePermit(t *testing.T) {
	s := newSharingStore(t, members{alice: true})
	conn := sharedConn(t, s)
	var asked []string
	u := externalUse(conn.ID)
	u.Permit = permitFunc(func(
		_ context.Context, p credentials.ProviderID, c credentials.ConnectionID, a credentials.Action,
	) (bool, error) {
		asked = append(asked, string(a))
		return false, nil
	})
	requireDenied(t, s, u, credentials.ActionProxy, "scope_or_role_missing")
	require.Equal(t, []string{"proxy"}, asked)
}

func TestSharedConnectionDeniedWhenNotShared(t *testing.T) {
	s := newSharingStore(t, members{alice: true})
	id := newConn(t, s, orgA, alice, shareable)
	requireDenied(t, s, externalUse(id), credentials.ActionProxy, "not_shared")
}

func TestSharedConnectionUnshareStopsUse(t *testing.T) {
	s := newSharingStore(t, members{alice: true})
	conn := sharedConn(t, s)
	require.NoError(t, s.SetShared(t.Context(), orgA, alice, conn.ID, false))
	ev := lastEvent(t, s, orgA)
	require.Equal(t, "unshare", ev.Action)
	require.Equal(t, alice, ev.Actor)
	require.Equal(t, conn.ID, ev.Connection)

	got, err := s.GetConnection(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.False(t, got.Shared)
	requireDenied(t, s, externalUse(conn.ID), credentials.ActionProxy, "not_shared")

	require.NoError(t, s.SetShared(t.Context(), orgA, alice, conn.ID, true))
	require.Equal(t, "share", lastEvent(t, s, orgA).Action)
	_, err = s.Authorize(t.Context(), externalUse(conn.ID), credentials.ActionProxy)
	require.NoError(t, err)
}

func TestSharedConnectionDeniedAfterMemberLeaves(t *testing.T) {
	m := members{alice: true}
	s := newSharingStore(t, m)
	conn := sharedConn(t, s)
	m[alice] = false
	requireDenied(t, s, externalUse(conn.ID), credentials.ActionProxy, "not_member")

	shared, err := s.ListSharedConnections(t.Context(), orgA)
	require.NoError(t, err)
	require.Empty(t, shared)
}

func TestSharedConnectionOwnerKeepsInternalUse(t *testing.T) {
	s := newSharingStore(t, members{alice: true})
	conn := sharedConn(t, s)
	// Another member's internal use stays denied, shared or not.
	u := use(orgA, conn.ID, credentials.ConsumerMCPGateway)
	u.Actor = bob
	requireDenied(t, s, u, credentials.ActionProxy, "not_owner")

	u.Actor = alice
	_, err := s.Authorize(t.Context(), u, credentials.ActionToken)
	require.NoError(t, err)
}

func TestSetSharedOnlyByItsMember(t *testing.T) {
	s := newSharingStore(t, members{alice: true, bob: true})
	conn := sharedConn(t, s)
	err := s.SetShared(t.Context(), orgA, bob, conn.ID, false)
	require.ErrorIs(t, err, credentials.ErrNotFound)
	err = s.SetShared(t.Context(), orgB, alice, conn.ID, false)
	require.ErrorIs(t, err, credentials.ErrNotFound)

	org := newConn(t, s, orgA, "", shareable)
	err = s.SetShared(t.Context(), orgA, alice, org, true)
	require.ErrorIs(t, err, credentials.ErrNotFound)
	err = s.SetShared(t.Context(), orgA, "", org, true)
	require.ErrorIs(t, err, credentials.ErrNotFound)

	got, err := s.GetConnection(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.True(t, got.Shared)
}

func TestSharedRefusedOnProviderThatCannotShare(t *testing.T) {
	s := newSharingStore(t, members{alice: true})
	in := credentials.ConnectInput{
		Org:      orgA,
		Member:   alice,
		Provider: "fake.example",
		Name:     "mine",
		Actor:    alice,
		Shared:   true,
	}
	_, err := s.ConnectWithForm(t.Context(), in, map[string]string{"token": "t"})
	require.ErrorIs(t, err, credentials.ErrNotShareable)
	_, err = s.StartConnection(t.Context(), in, "https://pear/cb")
	require.ErrorIs(t, err, credentials.ErrNotShareable)

	// An org connection is the org's already: it cannot be shared either.
	in.Provider, in.Member = shareable, ""
	_, err = s.ConnectWithForm(t.Context(), in, map[string]string{"token": "t"})
	require.ErrorIs(t, err, credentials.ErrNotShareable)

	id := newConn(t, s, orgA, alice, "fake.example")
	err = s.SetShared(t.Context(), orgA, alice, id, true)
	require.ErrorIs(t, err, credentials.ErrNotShareable)
	requireDenied(t, s, externalUse(id), credentials.ActionProxy, "not_shared")
}

func TestListSharedConnections(t *testing.T) {
	s := newSharingStore(t, members{alice: true, bob: true})
	shared := sharedConn(t, s)
	newConn(t, s, orgA, bob, shareable) // not shared
	newConn(t, s, orgA, "", shareable)  // the org's
	other, err := s.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: orgB, Member: alice, Provider: shareable, Name: "b", Actor: alice, Shared: true,
	}, map[string]string{"token": "t"})
	require.NoError(t, err)
	require.True(t, other.Shared)

	got, err := s.ListSharedConnections(t.Context(), orgA)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, shared.ID, got[0].ID)
	require.Equal(t, alice, got[0].Member)
}

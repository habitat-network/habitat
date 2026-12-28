package credentials_test

import (
	"context"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
)

const alice = syntax.DID("did:plc:alice")

type members map[syntax.DID]bool

func (m members) IsMember(_ context.Context, _, did syntax.DID) (bool, error) { return m[did], nil }

type pausedSet map[credentials.ConsumerID]bool

func (p pausedSet) Paused(_ context.Context, _ syntax.DID, c credentials.ConsumerID) (bool, error) {
	return p[c], nil
}

func newConn(
	t *testing.T,
	s *credentials.Store,
	org, member syntax.DID,
	p credentials.ProviderID,
) credentials.ConnectionID {
	t.Helper()
	id, err := s.InsertConnection(t.Context(), org, member, p, "", "c", nil,
		credentials.Credential{Data: []byte("x")})
	require.NoError(t, err)
	return id
}

func use(org syntax.DID, c credentials.ConnectionID, who credentials.ConsumerID) credentials.Use {
	return credentials.Use{Org: org, Connection: c, Consumer: who, Actor: alice}
}

func lastEvent(t *testing.T, s *credentials.Store, org syntax.DID) credentials.Event {
	t.Helper()
	evs, err := s.ListEvents(t.Context(), org, "", 1, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	return evs[0]
}

func requireDenied(
	t *testing.T,
	s *credentials.Store,
	u credentials.Use,
	a credentials.Action,
	detail string,
) {
	t.Helper()
	_, err := s.Authorize(t.Context(), u, a)
	require.ErrorIs(t, err, credentials.ErrDenied)
	ev := lastEvent(t, s, u.Org)
	require.Equal(t, "denied", ev.Outcome)
	require.Equal(t, detail, ev.Detail)
	require.Equal(t, string(a), ev.Action)
}

const (
	bob         = syntax.DID("did:plc:bob")
	externalApp = credentials.ConsumerID("https://app.example/client.json")
)

func TestAuthorizeOrgConnectionNeedsNoGrant(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake.example")
	got, err := s.Authorize(
		t.Context(),
		credentials.Use{Org: orgA, Connection: id, Consumer: externalApp},
		credentials.ActionProxy,
	)
	require.NoError(t, err)
	require.Equal(t, id, got)
}

func TestAuthorizeExternalConsumerDeniedMemberConnection(t *testing.T) {
	s, _, _ := newStore(t, credentials.WithMembership(members{alice: true}))
	id := newConn(t, s, orgA, alice, "fake.example")
	requireDenied(t, s, use(orgA, id, externalApp), credentials.ActionProxy, "not_shared")
}

func TestAuthorizeInternalConsumerDeniedOtherMember(t *testing.T) {
	s, _, _ := newStore(t, credentials.WithMembership(members{alice: true, bob: true}))
	id := newConn(t, s, orgA, alice, "fake.example")
	u := use(orgA, id, credentials.ConsumerMCPGateway)
	u.Actor = bob
	requireDenied(t, s, u, credentials.ActionProxy, "not_owner")

	u.Actor = ""
	requireDenied(t, s, u, credentials.ActionProxy, "not_owner")
}

func TestAuthorizeInternalConsumerOwnConnection(t *testing.T) {
	s, _, _ := newStore(t, credentials.WithMembership(members{alice: true}))
	id := newConn(t, s, orgA, alice, "fake.example")
	got, err := s.Authorize(t.Context(),
		use(orgA, id, credentials.ConsumerMCPGateway), credentials.ActionProxy)
	require.NoError(t, err)
	require.Equal(t, id, got)
}

func TestAuthorizeDepartedMemberDenied(t *testing.T) {
	m := members{alice: true}
	s, _, _ := newStore(t, credentials.WithMembership(m))
	id := newConn(t, s, orgA, alice, "fake.example")
	u := use(orgA, id, credentials.ConsumerMCPGateway)
	_, err := s.Authorize(t.Context(), u, credentials.ActionProxy)
	require.NoError(t, err)

	m[alice] = false
	requireDenied(t, s, u, credentials.ActionProxy, "not_member")
}

func TestAuthorizeMemberFailsClosedWithoutMembership(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, alice, "fake.example")
	requireDenied(t, s, use(orgA, id, credentials.ConsumerMCPGateway),
		credentials.ActionProxy, "not_member")
}

func TestAuthorizeExternalConsumerDeniedPrivateProvider(t *testing.T) {
	p := credtest.NewFake("generic-api-key", "api.example.com").Provider()
	p.Private = true
	reg, err := credentials.NewRegistry(p)
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	id := newConn(t, s, orgA, "", "generic-api-key")
	requireDenied(t, s, use(orgA, id, externalApp), credentials.ActionProxy, "private_provider")

	_, err = s.Authorize(t.Context(),
		use(orgA, id, credentials.ConsumerLLMGateway), credentials.ActionProxy)
	require.NoError(t, err)
}

func TestAuthorizeInactive(t *testing.T) {
	s, db, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake.example")
	require.NoError(t, db.Exec(
		"UPDATE credential_connections SET status = ? WHERE id = ?", "needs_reauth", id).Error)
	requireDenied(t, s, use(orgA, id, externalApp), credentials.ActionProxy, "inactive")
}

func TestAuthorizePaused(t *testing.T) {
	s, _, _ := newStore(t, credentials.WithConsumerStatus(pausedSet{externalApp: true}))
	id := newConn(t, s, orgA, "", "fake.example")
	requireDenied(t, s, use(orgA, id, externalApp), credentials.ActionProxy, "paused")
}

func TestAuthorizeOtherOrg(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake.example")
	requireDenied(t, s, use(orgB, id, externalApp), credentials.ActionProxy, "not_found")
}

func TestAuthorizeOrder(t *testing.T) {
	// Inactive wins over paused; paused wins over not_owner.
	s, db, _ := newStore(t, credentials.WithConsumerStatus(pausedSet{externalApp: true}))
	id := newConn(t, s, orgA, alice, "fake.example")
	u := use(orgA, id, externalApp)
	requireDenied(t, s, u, credentials.ActionProxy, "paused")
	require.NoError(t, db.Exec("UPDATE credential_connections SET status = 'revoked'").Error)
	requireDenied(t, s, u, credentials.ActionProxy, "inactive")
}

func TestDeleteConnectionRecordsDisconnectDetail(t *testing.T) {
	s, db, fake := newStore(t)
	_ = fake
	id := newConn(t, s, orgA, "", "fake.example")
	require.NoError(t, db.Exec(
		"UPDATE credential_connections SET credential_enc = 'garbage' WHERE id = ?", id).Error)
	require.NoError(t, s.DeleteConnection(t.Context(), orgA, id, alice))
	ev := lastEvent(t, s, orgA)
	require.Equal(t, "disconnect", ev.Action)
	require.Equal(t, "disconnect_skipped", ev.Detail)
	require.Equal(t, alice, ev.Actor)
}

// permitFunc is a [credentials.Permit] from a function.
type permitFunc func(
	ctx context.Context, provider credentials.ProviderID, c credentials.ConnectionID, a credentials.Action,
) (bool, error)

func (f permitFunc) Allows(
	ctx context.Context,
	provider credentials.ProviderID,
	c credentials.ConnectionID,
	a credentials.Action,
) (bool, error) {
	return f(ctx, provider, c, a)
}

// HoldsAny is true: a test's function refuses by connection.
func (f permitFunc) HoldsAny(context.Context, credentials.Action) (bool, error) {
	return true, nil
}

// proxyOnly permits proxy on any connection and records what it was asked.
func proxyOnly(asked *[]string) credentials.Permit {
	return permitFunc(func(
		_ context.Context, p credentials.ProviderID, c credentials.ConnectionID, a credentials.Action,
	) (bool, error) {
		*asked = append(*asked, string(p)+" "+string(c)+" "+string(a))
		return a == credentials.ActionProxy, nil
	})
}

func TestAuthorizeByPermitNeedsNoGrantRow(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake.example")
	var asked []string
	u := use(orgA, id, "app:x")
	u.Permit = proxyOnly(&asked)
	got, err := s.Authorize(t.Context(), u, credentials.ActionProxy)
	require.NoError(t, err)
	require.Equal(t, id, got)
	require.Equal(t, []string{"fake.example " + string(id) + " proxy"}, asked)
	requireDenied(t, s, u, credentials.ActionToken, "scope_or_role_missing")
}

func TestAuthorizeByPermitKeepsTheConnectionChecks(t *testing.T) {
	s, db, _ := newStore(t, credentials.WithConsumerStatus(pausedSet{"app:paused": true}))
	id := newConn(t, s, orgA, "", "fake.example")
	var asked []string
	paused := use(orgA, id, "app:paused")
	paused.Permit = proxyOnly(&asked)
	requireDenied(t, s, paused, credentials.ActionProxy, "paused")

	u := use(orgA, id, "app:x")
	u.Permit = proxyOnly(&asked)
	require.NoError(t, db.Exec(
		"UPDATE credential_connections SET status = ? WHERE id = ?", "revoked", id).Error)
	requireDenied(t, s, u, credentials.ActionProxy, "inactive")

	other := use(orgB, id, "app:x")
	other.Permit = proxyOnly(&asked)
	requireDenied(t, s, other, credentials.ActionProxy, "not_found")
}

func TestAuthorizeByPermitFailureIsAnError(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake.example")
	u := use(orgA, id, "app:x")
	u.Permit = permitFunc(func(
		context.Context, credentials.ProviderID, credentials.ConnectionID, credentials.Action,
	) (bool, error) {
		return false, context.DeadlineExceeded
	})
	_, err := s.Authorize(t.Context(), u, credentials.ActionProxy)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, credentials.ErrDenied)
	require.Equal(t, "error", lastEvent(t, s, orgA).Outcome)
}

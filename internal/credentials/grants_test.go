package credentials_test

import (
	"context"
	"net/http"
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

// bareProvider implements only Provider.
type bareProvider struct{}

func (bareProvider) ID() credentials.ProviderID { return "bare" }
func (bareProvider) Hosts(credentials.Params, credentials.Params) ([]credentials.HostRule, error) {
	return []credentials.HostRule{"api.example.com"}, nil
}
func (bareProvider) Authorize(*http.Request, credentials.Source) error { return nil }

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
	requireDenied(t, s, use(orgA, id, externalApp), credentials.ActionProxy, "not_owner")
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
	fake := credtest.NewFake("generic-api-key", "api.example.com")
	reg, err := credentials.NewRegistry(fake)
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

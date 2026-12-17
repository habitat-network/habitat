package credentials_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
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

func TestGrantTokenNeedsExporter(t *testing.T) {
	reg, err := credentials.NewRegistry(bareProvider{})
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	id := newConn(t, s, orgA, "", "bare")
	for _, a := range []credentials.Action{credentials.ActionToken, credentials.ActionVerify} {
		err = s.Grant(t.Context(), orgA, id, "app:x", []credentials.Action{a}, alice)
		require.ErrorIs(t, err, credentials.ErrNotSupported)
	}
	require.NoError(t, s.Grant(t.Context(), orgA, id, "app:x",
		[]credentials.Action{credentials.ActionProxy}, alice))
}

func TestGrantEmptyActions(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake")
	require.Error(t, s.Grant(t.Context(), orgA, id, "app:x", nil, alice))
}

func TestGrantMemberConnectionExternalDenied(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, alice, "fake")
	err := s.Grant(
		t.Context(),
		orgA,
		id,
		"app:x",
		[]credentials.Action{credentials.ActionProxy},
		alice,
	)
	require.ErrorIs(t, err, credentials.ErrDenied)
	require.NoError(t, s.Grant(t.Context(), orgA, id, credentials.ConsumerLLMGateway,
		[]credentials.Action{credentials.ActionProxy}, alice))
}

func TestGrantReplacesAndLists(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, "app:x",
		[]credentials.Action{credentials.ActionProxy, credentials.ActionToken}, alice))
	require.NoError(t, s.Grant(t.Context(), orgA, id, "app:x",
		[]credentials.Action{credentials.ActionVerify}, alice))
	gs, err := s.ListGrants(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Len(t, gs, 1)
	require.Equal(t, []credentials.Action{credentials.ActionVerify}, gs[0].Actions)
	require.Equal(t, alice, gs[0].GrantedBy)
	require.Equal(t, "grant", lastEvent(t, s, orgA).Action)

	_, err = s.ListGrants(t.Context(), orgB, id)
	require.ErrorIs(t, err, credentials.ErrNotFound)
}

func TestAuthorizeOk(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, "app:x",
		[]credentials.Action{credentials.ActionProxy}, alice))
	got, err := s.Authorize(
		t.Context(),
		credentials.Use{Org: orgA, Connection: id, Consumer: "app:x"},
		credentials.ActionProxy,
	)
	require.NoError(t, err)
	require.Equal(t, id, got)
}

func TestAuthorizeNoGrant(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake")
	requireDenied(t, s, use(orgA, id, "app:x"), credentials.ActionProxy, "no_grant")
}

func TestAuthorizeActionMissing(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, "app:x",
		[]credentials.Action{credentials.ActionProxy}, alice))
	requireDenied(t, s, use(orgA, id, "app:x"), credentials.ActionToken, "no_grant")
}

func TestAuthorizeInactive(t *testing.T) {
	s, db, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, "app:x",
		[]credentials.Action{credentials.ActionProxy}, alice))
	require.NoError(t, db.Exec(
		"UPDATE credential_connections SET status = ? WHERE id = ?", "needs_reauth", id).Error)
	requireDenied(t, s, use(orgA, id, "app:x"), credentials.ActionProxy, "inactive")
}

func TestAuthorizePaused(t *testing.T) {
	s, _, _ := newStore(t, credentials.WithConsumerStatus(pausedSet{"app:x": true}))
	id := newConn(t, s, orgA, "", "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, "app:x",
		[]credentials.Action{credentials.ActionProxy}, alice))
	requireDenied(t, s, use(orgA, id, "app:x"), credentials.ActionProxy, "paused")
}

func TestAuthorizeMemberLeft(t *testing.T) {
	m := members{alice: true}
	s, _, _ := newStore(t, credentials.WithMembership(m))
	id := newConn(t, s, orgA, alice, "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, credentials.ConsumerMCPGateway,
		[]credentials.Action{credentials.ActionProxy}, alice))
	u := use(orgA, id, credentials.ConsumerMCPGateway)
	_, err := s.Authorize(t.Context(), u, credentials.ActionProxy)
	require.NoError(t, err)

	m[alice] = false
	requireDenied(t, s, u, credentials.ActionProxy, "not_member")
}

func TestAuthorizeMemberFailsClosedWithoutMembership(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, alice, "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, credentials.ConsumerMCPGateway,
		[]credentials.Action{credentials.ActionProxy}, alice))
	requireDenied(t, s, use(orgA, id, credentials.ConsumerMCPGateway),
		credentials.ActionProxy, "not_member")
}

func TestAuthorizeOtherOrg(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, "app:x",
		[]credentials.Action{credentials.ActionProxy}, alice))
	requireDenied(t, s, use(orgB, id, "app:x"), credentials.ActionProxy, "not_found")
}

func TestAuthorizeOrder(t *testing.T) {
	// Inactive wins over paused; paused wins over not_member.
	s, db, _ := newStore(t, credentials.WithConsumerStatus(pausedSet{"pear:mcp-gateway": true}))
	id := newConn(t, s, orgA, alice, "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, credentials.ConsumerMCPGateway,
		[]credentials.Action{credentials.ActionProxy}, alice))
	u := use(orgA, id, credentials.ConsumerMCPGateway)
	requireDenied(t, s, u, credentials.ActionProxy, "paused")
	require.NoError(t, db.Exec("UPDATE credential_connections SET status = 'revoked'").Error)
	requireDenied(t, s, u, credentials.ActionProxy, "inactive")
}

func TestRevokeEndsAccess(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake")
	require.NoError(t, s.Grant(t.Context(), orgA, id, "app:x",
		[]credentials.Action{credentials.ActionProxy}, alice))
	u := use(orgA, id, "app:x")
	_, err := s.Authorize(t.Context(), u, credentials.ActionProxy)
	require.NoError(t, err)
	require.NoError(t, s.Revoke(t.Context(), orgA, id, "app:x", alice))
	require.Equal(t, "revoke", lastEvent(t, s, orgA).Action)
	requireDenied(t, s, u, credentials.ActionProxy, "no_grant")
}

func TestDeleteConnectionRecordsDisconnectDetail(t *testing.T) {
	s, db, fake := newStore(t)
	_ = fake
	id := newConn(t, s, orgA, "", "fake")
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
	ctx context.Context, provider credentials.ProviderID, c credentials.ConnectionID, a credentials.Action,
) (bool, error) {
	return f(ctx, provider, c, a)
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
	id := newConn(t, s, orgA, "", "fake")
	var asked []string
	u := use(orgA, id, "app:x")
	u.Permit = proxyOnly(&asked)
	got, err := s.Authorize(t.Context(), u, credentials.ActionProxy)
	require.NoError(t, err)
	require.Equal(t, id, got)
	require.Equal(t, []string{"fake " + string(id) + " proxy"}, asked)
	requireDenied(t, s, u, credentials.ActionToken, "scope_or_role_missing")
}

func TestAuthorizeByPermitKeepsTheConnectionChecks(t *testing.T) {
	s, db, _ := newStore(t, credentials.WithConsumerStatus(pausedSet{"app:paused": true}))
	id := newConn(t, s, orgA, "", "fake")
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
	id := newConn(t, s, orgA, "", "fake")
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

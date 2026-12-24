package credentials_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
)

// formOnly is f with no capability but its Authorizer and FormConnector.
func formOnly(f *credtest.FakeProvider) credentials.Provider {
	return credentials.Provider{ID: f.PID, Hosts: f.Hosts, Authorizer: f, Form: f}
}

// redirectOnly is f with no capability but its Authorizer and
// RedirectConnector.
func redirectOnly(f *credtest.FakeProvider) credentials.Provider {
	return credentials.Provider{ID: f.PID, App: "fake", Hosts: f.Hosts, Authorizer: f, Redirect: f}
}

func storeWith(
	t *testing.T,
	p credentials.Provider,
	opts ...credentials.Option,
) *credentials.Store {
	t.Helper()
	reg, err := credentials.NewRegistry(p)
	require.NoError(t, err)
	return newStoreWithRegistry(t, reg, opts...)
}

func TestConnectOptionForm(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	s := storeWith(t, formOnly(fake), credentials.WithClients(nil))

	opt, err := s.ConnectOptionFor(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectForm, opt.Kind)
	require.Equal(t, fake.Fields(), opt.Fields)
}

func TestConnectOptionRedirectWithOrgClient(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	s := storeWith(t, redirectOnly(fake), credentials.WithClients(nil))
	_, err := s.PutClient(t.Context(), orgA, orgClient("c1"))
	require.NoError(t, err)

	opt, err := s.ConnectOptionFor(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectRedirect, opt.Kind)
	require.Empty(t, opt.Fields)

	// Another org's client is not orgB's.
	_, err = s.ConnectOptionFor(t.Context(), orgB, "fake.example")
	require.ErrorIs(t, err, credentials.ErrNoClient)
}

func TestConnectOptionRedirectWithHabitatClient(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	s := storeWith(t, redirectOnly(fake))
	opt, err := s.ConnectOptionFor(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectRedirect, opt.Kind)
}

func TestConnectOptionBothConnectorsIsRedirect(t *testing.T) {
	s, _, _ := newStore(t)
	opt, err := s.ConnectOptionFor(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectRedirect, opt.Kind)
}

// A provider with both connectors connects a member through its form, which
// needs no client: GitHub installs an app for an org and takes a member's
// token.
func TestMemberConnectOptionBothConnectorsIsForm(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	s := storeWith(t, fake.Provider(), credentials.WithClients(nil))

	opt, err := s.MemberConnectOptionFor(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectForm, opt.Kind)
	require.Equal(t, fake.Fields(), opt.Fields)
	_, err = s.ConnectOptionFor(t.Context(), orgA, "fake.example")
	require.ErrorIs(t, err, credentials.ErrNoClient)

	conn, err := s.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: orgA, Member: alice, Provider: "fake.example", Name: "mine", Actor: alice,
	}, map[string]string{"token": "k"})
	require.NoError(t, err)
	require.Equal(t, alice, conn.Member)
}

func TestMemberConnectOptionRedirectOnlyNeedsAClient(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	s := storeWith(t, redirectOnly(fake), credentials.WithClients(nil))
	_, err := s.MemberConnectOptionFor(t.Context(), orgA, "fake.example")
	require.ErrorIs(t, err, credentials.ErrNoClient)
	_, err = s.PutClient(t.Context(), orgA, orgClient("c1"))
	require.NoError(t, err)
	opt, err := s.MemberConnectOptionFor(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectRedirect, opt.Kind)
}

func TestConnectOptionUnknownProvider(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.ConnectOptionFor(t.Context(), orgA, "nope")
	require.ErrorIs(t, err, credentials.ErrNotFound)
}

func TestStoreSupports(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	full := storeWith(t, fake.Provider())
	require.True(t, full.Supports("fake.example", credentials.ActionProxy))
	require.True(t, full.Supports("fake.example", credentials.ActionToken))
	require.True(t, full.Supports("fake.example", credentials.ActionVerify))
	require.False(t, full.Supports("fake.example", credentials.Action("other")))
	require.False(t, full.Supports("nope", credentials.ActionProxy))

	bare := storeWith(t, formOnly(fake))
	require.True(t, bare.Supports("fake.example", credentials.ActionProxy))
	require.False(t, bare.Supports("fake.example", credentials.ActionToken))
	require.False(t, bare.Supports("fake.example", credentials.ActionVerify))
}

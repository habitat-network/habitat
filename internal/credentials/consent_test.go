package credentials_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
)

// formOnly hides every optional interface of the fake except FormConnector.
type formOnly struct {
	credentials.Provider
	credentials.FormConnector
}

// redirectOnly hides every optional interface of the fake except RedirectConnector.
type redirectOnly struct {
	credentials.Provider
	credentials.RedirectConnector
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
	s := storeWith(t, formOnly{fake, fake})

	opt, err := s.ConnectOption(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectForm, opt.Kind)
	require.Equal(t, fake.Fields(), opt.Fields)
	require.Empty(t, opt.Integration)
	require.Empty(t, opt.Preset)
}

func TestConnectOptionRedirectUsesOrgIntegration(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	s := storeWith(t, redirectOnly{fake, fake})
	_, err := s.PutIntegration(t.Context(), orgA, credentials.NewIntegration{
		Provider: "fake.example", Name: "first", ClientID: "c1",
	})
	require.NoError(t, err)
	first, err := s.ListIntegrations(t.Context(), orgA)
	require.NoError(t, err)
	require.Len(t, first, 1)
	// "a-later" sorts before "first" by name, so ordering must be by creation.
	_, err = s.PutIntegration(t.Context(), orgA, credentials.NewIntegration{
		Provider: "fake.example", Name: "a-later", ClientID: "c2",
	})
	require.NoError(t, err)
	_, err = s.PutIntegration(t.Context(), orgB, credentials.NewIntegration{
		Provider: "fake.example", Name: "other-org", ClientID: "c3",
	})
	require.NoError(t, err)

	opt, err := s.ConnectOption(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectRedirect, opt.Kind)
	require.Equal(t, first[0].ID, opt.Integration)
	require.Empty(t, opt.Preset)
	require.Empty(t, opt.Fields)
}

func TestConnectOptionRedirectFallsBackToPreset(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	s := storeWith(t, redirectOnly{fake, fake},
		credentials.WithPresets(map[credentials.ProviderID]credentials.IntegrationConfig{
			"fake.example": {ClientID: "preset"},
		}))

	opt, err := s.ConnectOption(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectRedirect, opt.Kind)
	require.Empty(t, opt.Integration)
	require.Equal(t, credentials.PresetID("fake.example"), opt.Preset)
}

func TestConnectOptionRedirectWithoutIntegration(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	s := storeWith(t, redirectOnly{fake, fake})
	_, err := s.PutIntegration(t.Context(), orgB, credentials.NewIntegration{
		Provider: "fake.example", Name: "other-org", ClientID: "c",
	})
	require.NoError(t, err)

	_, err = s.ConnectOption(t.Context(), orgA, "fake.example")
	require.ErrorIs(t, err, credentials.ErrNoIntegration)
}

func TestConnectOptionBothConnectorsIsRedirect(t *testing.T) {
	s, _, _ := newStore(t,
		credentials.WithPresets(map[credentials.ProviderID]credentials.IntegrationConfig{
			"fake.example": {ClientID: "preset"},
		}))
	opt, err := s.ConnectOption(t.Context(), orgA, "fake.example")
	require.NoError(t, err)
	require.Equal(t, credentials.ConnectRedirect, opt.Kind)
}

func TestConnectOptionNoConnector(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	s := storeWith(t, struct{ credentials.Provider }{fake})
	_, err := s.ConnectOption(t.Context(), orgA, "fake.example")
	require.ErrorIs(t, err, credentials.ErrNotSupported)
}

func TestConnectOptionUnknownProvider(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.ConnectOption(t.Context(), orgA, "nope")
	require.ErrorIs(t, err, credentials.ErrNotFound)
}

func TestStoreSupports(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	full := storeWith(t, fake)
	require.True(t, full.Supports("fake.example", credentials.ActionProxy))
	require.True(t, full.Supports("fake.example", credentials.ActionToken))
	require.True(t, full.Supports("fake.example", credentials.ActionVerify))
	require.False(t, full.Supports("fake.example", credentials.Action("other")))
	require.False(t, full.Supports("nope", credentials.ActionProxy))

	bare := storeWith(t, struct{ credentials.Provider }{fake})
	require.True(t, bare.Supports("fake.example", credentials.ActionProxy))
	require.False(t, bare.Supports("fake.example", credentials.ActionToken))
	require.False(t, bare.Supports("fake.example", credentials.ActionVerify))
}

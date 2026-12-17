package credentials_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

func TestStoreLegacyIntegrationConfigOpensSecret(t *testing.T) {
	s, _, _ := newStore(
		t,
		credentials.WithPresetSecrets(map[credentials.PresetID]credentials.PresetApp{
			"google": {ClientID: "preset-cid", Secret: credentials.IntegrationSecret("flag")},
		}),
	)
	own, err := s.PutIntegration(t.Context(), orgA, credentials.NewIntegration{
		Provider: "fake", Name: "own", ClientID: "cid", Scopes: []string{"a"},
		Config: credentials.Params{"k": "v"}, Secret: credentials.IntegrationSecret("sealed"),
	})
	require.NoError(t, err)
	cfg, err := s.LegacyIntegrationConfig(t.Context(), orgA, own.ID, "fake")
	require.NoError(t, err)
	require.Equal(t, credentials.IntegrationConfig{
		ClientID: "cid", Scopes: []string{"a"}, Config: credentials.Params{"k": "v"},
		Secret: credentials.IntegrationSecret("sealed"),
	}, cfg)

	preset, err := s.PutIntegration(t.Context(), orgA, credentials.NewIntegration{
		Provider: "fake", Name: "preset", Preset: "google",
	})
	require.NoError(t, err)
	cfg, err = s.LegacyIntegrationConfig(t.Context(), orgA, preset.ID, "fake")
	require.NoError(t, err)
	require.Equal(t, "preset-cid", cfg.ClientID)
	require.Equal(t, credentials.IntegrationSecret("flag"), cfg.Secret)

	// Another org's, another provider's or no integration isn't found.
	_, err = s.LegacyIntegrationConfig(t.Context(), orgB, own.ID, "fake")
	require.ErrorIs(t, err, credentials.ErrNotFound)
	_, err = s.LegacyIntegrationConfig(t.Context(), orgA, own.ID, "other")
	require.ErrorIs(t, err, credentials.ErrNotFound)
	_, err = s.LegacyIntegrationConfig(t.Context(), orgA, "", "fake")
	require.ErrorIs(t, err, credentials.ErrNotFound)
}

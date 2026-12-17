package credentials

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// LegacyIntegrationConfig returns the org's integration id of provider with
// its secret opened: a preset's from WithPresetSecrets, else the sealed one.
// It is the one method that returns a secret, and is temporary: mcpgateway's
// token vault signs members in with it until their sign-ins move to
// connections, which removes it.
func (s *Store) LegacyIntegrationConfig(
	ctx context.Context,
	org syntax.DID,
	id IntegrationID,
	provider ProviderID,
) (IntegrationConfig, error) {
	if id == "" {
		return IntegrationConfig{}, ErrNotFound
	}
	return s.integrationConfig(ctx, s.db, org, id, provider)
}

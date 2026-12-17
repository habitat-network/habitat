package credentials

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// ConnectKind is how an org connection can be made.
type ConnectKind string

const (
	ConnectForm     ConnectKind = "form"
	ConnectRedirect ConnectKind = "redirect"
)

// ErrNoIntegration: a redirect provider with no org integration and no preset.
var ErrNoIntegration = errors.New("credentials: provider has no integration for this org")

// ConnectOption says how an org connection of a provider can be made now.
type ConnectOption struct {
	Kind   ConnectKind
	Fields []Field // ConnectForm only
	// Integration is the org's integration a ConnectRedirect uses; empty when
	// a preset serves.
	Integration IntegrationID
	// Preset is set for a ConnectRedirect served by the provider's preset.
	Preset PresetID
}

// ConnectOption reports how an org connection of provider can be made. A
// provider with a redirect connector is ConnectRedirect even if it has a
// form too, using the org's earliest created integration for it, else its
// preset, else ErrNoIntegration. It returns ErrNotFound for an unregistered
// provider and ErrNotSupported for one with no connector.
func (s *Store) ConnectOption(
	ctx context.Context,
	org syntax.DID,
	provider ProviderID,
) (ConnectOption, error) {
	p, ok := s.reg.Get(provider)
	if !ok {
		return ConnectOption{}, ErrNotFound
	}
	if _, ok := p.(RedirectConnector); ok {
		var row integrationRow
		err := s.db.WithContext(ctx).
			Where("org_did = ? AND provider = ?", org, provider).
			Order("created_at, id").Limit(1).Take(&row).Error
		switch {
		case err == nil:
			return ConnectOption{Kind: ConnectRedirect, Integration: IntegrationID(row.ID)}, nil
		case !errors.Is(notFound(err), ErrNotFound):
			return ConnectOption{}, fmt.Errorf("credentials: find integration: %w", err)
		}
		if _, ok := s.presets[provider]; ok {
			return ConnectOption{Kind: ConnectRedirect, Preset: PresetID(provider)}, nil
		}
		return ConnectOption{}, ErrNoIntegration
	}
	if fc, ok := p.(FormConnector); ok {
		return ConnectOption{Kind: ConnectForm, Fields: fc.Fields()}, nil
	}
	return ConnectOption{}, ErrNotSupported
}

// Supports reports whether provider can serve action: token needs a
// TokenExporter, verify a WebhookVerifier, proxy any provider.
func (s *Store) Supports(provider ProviderID, action Action) bool {
	p, ok := s.reg.Get(provider)
	if !ok {
		return false
	}
	switch action {
	case ActionProxy:
		return true
	case ActionToken:
		_, ok = p.(TokenExporter)
		return ok
	case ActionVerify:
		_, ok = p.(WebhookVerifier)
		return ok
	}
	return false
}

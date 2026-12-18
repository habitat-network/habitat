package credentials

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// LoadSource looks up the org's connection and loads its source.
func (s *Store) LoadSource(
	ctx context.Context,
	org syntax.DID,
	id ConnectionID,
) (Provider, Source, error) {
	row, err := s.getRow(ctx, org, id)
	if err != nil {
		return Provider{}, Source{}, err
	}
	return s.loadSource(ctx, row)
}

// InsertConnection exposes insertConnection.
func (s *Store) InsertConnection(
	ctx context.Context,
	org, member syntax.DID,
	provider ProviderID,
	integration IntegrationID,
	name string,
	params Params,
	c Credential,
) (ConnectionID, error) {
	return s.insertConnection(ctx, org, member, provider, integration, name, params, c)
}

// Authorize exposes authorize, returning the connection's ID.
func (s *Store) Authorize(ctx context.Context, u Use, a Action) (ConnectionID, error) {
	row, err := s.authorize(ctx, u, a)
	return ConnectionID(row.ID), err
}

// Record exposes record.
func (s *Store) Record(ctx context.Context, e Event) { s.record(ctx, e) }

// Fresh looks up the org's connection and runs fresh on it.
func (s *Store) Fresh(
	ctx context.Context,
	org syntax.DID,
	id ConnectionID,
	force bool,
) (Provider, Source, error) {
	row, err := s.getRow(ctx, org, id)
	if err != nil {
		return Provider{}, Source{}, err
	}
	return s.fresh(ctx, row, force)
}

// SaveCredential exposes saveCredential, as another instance's write.
func (s *Store) SaveCredential(ctx context.Context, id ConnectionID, c Credential) error {
	return s.saveCredential(s.db.WithContext(ctx), id, c)
}

// SetMaxProxyBody sets maxProxyBody and returns a func restoring it.
func SetMaxProxyBody(n int64) func() {
	old := maxProxyBody
	maxProxyBody = n
	return func() { maxProxyBody = old }
}

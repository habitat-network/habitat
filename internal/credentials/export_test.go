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
		return nil, Source{}, err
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

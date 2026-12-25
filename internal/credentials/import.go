package credentials

import (
	"context"
	"errors"
)

const detailImport = "import"

// ImportConnection creates a connection from a credential obtained elsewhere,
// for moving data from an older store. It validates hosts like a connect,
// and records a "connect" event with detail "import". in.Reconnect must be empty.
func (s *Store) ImportConnection(
	ctx context.Context,
	in ConnectInput,
	cred Credential,
) (Connection, error) {
	if in.Reconnect != "" {
		return Connection{}, errors.New("credentials: an import cannot reconnect")
	}
	p, client, err := s.connectTarget(ctx, &in)
	if err != nil {
		return Connection{}, err
	}
	return s.finishConnect(ctx, p, client, in, cred, in.Params, detailImport)
}

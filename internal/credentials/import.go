package credentials

import (
	"context"
	"errors"
)

const detailImport = "import"

// ImportConnection creates a connection from a credential obtained elsewhere,
// for moving data from an older store. It validates hosts and grants a
// member connection to the MCP gateway like a connect, and records a
// "connect" event with detail "import". in.Reconnect must be empty.
func (s *Store) ImportConnection(
	ctx context.Context,
	in ConnectInput,
	cred Credential,
) (Connection, error) {
	if in.Reconnect != "" {
		return Connection{}, errors.New("credentials: an import cannot reconnect")
	}
	p, cfg, err := s.connectTarget(ctx, in)
	if err != nil {
		return Connection{}, err
	}
	return s.finishConnect(ctx, p, cfg, in, cred, in.Params, detailImport)
}

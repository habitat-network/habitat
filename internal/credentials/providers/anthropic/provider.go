// Package anthropic is the credentials provider for Anthropic API keys: the key a
// connection holds is sent in the x-api-key header.
package anthropic

import (
	"context"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "anthropic"

// defaultHost is used when a connection has no baseUrl.
const defaultHost = "api.anthropic.com"

type provider struct{ helpers.APIKey }

// New returns the anthropic provider.
func New() credentials.Provider {
	return provider{helpers.APIKey{Header: "x-api-key", Format: "%s"}}
}

func (provider) ID() credentials.ProviderID { return ID }

// Hosts is the host of the connection's baseUrl param, or the default API host.
func (provider) Hosts(params, _ credentials.Params) ([]credentials.HostRule, error) {
	return helpers.BaseURLHosts(params, defaultHost)
}

// Fields adds an optional base URL to the API key field.
func (p provider) Fields() []credentials.Field {
	return append(p.APIKey.Fields(),
		credentials.Field{Name: helpers.BaseURLParam, Label: "Base URL (optional)"})
}

// Submit stores the key, and the base URL in the params when one is given.
func (p provider) Submit(
	ctx context.Context,
	values map[string]string,
	in credentials.IntegrationConfig,
) (credentials.Credential, credentials.Params, error) {
	params := credentials.Params{}
	if v := values[helpers.BaseURLParam]; v != "" {
		params[helpers.BaseURLParam] = v
	}
	if _, err := p.Hosts(params, nil); err != nil {
		return credentials.Credential{}, nil, err
	}
	cred, _, err := p.APIKey.Submit(ctx, values, in)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	if len(params) == 0 {
		params = nil
	}
	return cred, params, nil
}

// Package anthropic is the credentials provider for Anthropic API keys: the key a
// connection holds is sent in the x-api-key header.
package anthropic

import (
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "anthropic.com"

// provider takes an optional baseUrl param; without one it uses the default
// API host.
type provider struct{ helpers.BaseURLAPIKey }

// New returns the anthropic provider.
func New() credentials.Provider {
	return provider{helpers.BaseURLAPIKey{
		APIKey:      helpers.APIKey{Header: "x-api-key", Format: "%s"},
		DefaultHost: "api.anthropic.com",
	}}
}

func (provider) ID() credentials.ProviderID { return ID }

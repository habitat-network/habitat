// Package openai is the credentials provider for OpenAI API keys: the key a
// connection holds is sent in the Authorization header.
package openai

import (
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "openai.com"

// provider takes an optional baseUrl param; without one it uses the default
// API host.
type provider struct{ helpers.BaseURLAPIKey }

// New returns the openai provider.
func New() credentials.Provider {
	return provider{helpers.BaseURLAPIKey{
		APIKey:      helpers.APIKey{Header: "Authorization", Format: "Bearer %s"},
		DefaultHost: "api.openai.com",
	}}
}

func (provider) ID() credentials.ProviderID { return ID }

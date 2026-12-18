// Package openai is the credentials provider for OpenAI API keys: the key a
// connection holds is sent in the Authorization header.
package openai

import (
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "openai.com"

// New returns the openai provider. It takes an optional baseUrl param;
// without one it uses the default API host.
func New() credentials.Provider {
	k := helpers.BaseURLAPIKey{
		APIKey:      helpers.APIKey{Header: "Authorization", Format: "Bearer %s"},
		DefaultHost: "api.openai.com",
	}
	return credentials.Provider{ID: ID, Hosts: k.Hosts, Authorizer: k, Form: k}
}

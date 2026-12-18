// Package ollama is the credentials provider for an Ollama server, which
// takes no key unless it sits behind a proxy that wants one. A connection
// names the server in the baseUrl param. The key, when there is one, is sent as
// a bearer token.
package ollama

import (
	"context"
	"net/http"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "ollama"

type provider struct{ helpers.APIKey }

// New returns the ollama provider.
func New() credentials.Provider {
	p := provider{}
	return credentials.Provider{ID: ID, Private: true, Hosts: p.Hosts, Authorizer: p, Form: p}
}

// Hosts is the host of the connection's baseUrl param, which is required.
func (provider) Hosts(params credentials.Params) ([]credentials.HostRule, error) {
	return helpers.BaseURLHosts(params, "")
}

// Fields is the base URL and an optional key.
func (p provider) Fields() []credentials.Field {
	key := p.APIKey.Fields()
	key[0].Optional = true
	return append([]credentials.Field{{Name: helpers.BaseURLParam, Label: "Base URL"}}, key...)
}

// Submit stores the base URL in the params and the key, which may be empty.
func (provider) Submit(
	_ context.Context,
	values map[string]string,
	_ credentials.IntegrationConfig,
) (credentials.Credential, credentials.Params, error) {
	params := credentials.Params{helpers.BaseURLParam: values[helpers.BaseURLParam]}
	if _, err := helpers.BaseURLHosts(params, ""); err != nil {
		return credentials.Credential{}, nil, err
	}
	return credentials.Credential{Data: []byte(values["apiKey"])}, params, nil
}

// Authorize sends the key as a bearer token, or nothing when there is none.
func (p provider) Authorize(req *http.Request, src credentials.Source) error {
	if len(src.Credential.Data) == 0 {
		return nil
	}
	return p.APIKey.Authorize(req, src)
}

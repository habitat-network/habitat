// Package gemini is the credentials provider for Gemini API keys:
// the key a connection holds is sent in the x-goog-api-key header. The
// langchaingo googleai client also adds it as the "key" query parameter, which
// the gateway strips so the store's header is the only credential sent.
package gemini

import (
	"context"
	"errors"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "ai.google.dev"

const host = "generativelanguage.googleapis.com"

type provider struct{ helpers.APIKey }

// New returns the gemini provider.
func New() credentials.Provider {
	p := provider{helpers.APIKey{Header: "x-goog-api-key", Format: "%s"}}
	return credentials.Provider{ID: ID, Name: "Gemini", Hosts: p.Hosts, Authorizer: p, Form: p}
}

// Hosts is the Google AI API host. A baseUrl is an error.
func (provider) Hosts(params credentials.Params) ([]credentials.HostRule, error) {
	if params[helpers.BaseURLParam] != "" {
		return nil, errors.New("gemini: base URL is not supported")
	}
	return []credentials.HostRule{host}, nil
}

// Submit stores the key.
func (p provider) Submit(
	ctx context.Context,
	values map[string]string,
	in credentials.Client,
) (credentials.Credential, credentials.Params, error) {
	if values[helpers.BaseURLParam] != "" {
		return credentials.Credential{}, nil, errors.New("gemini: base URL is not supported")
	}
	return p.APIKey.Submit(ctx, values, in)
}

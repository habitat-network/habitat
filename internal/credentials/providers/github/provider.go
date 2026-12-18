// Package github is the credentials provider for GitHub, connected with a
// personal access token the member pastes: GitHub's MCP server needs an
// OAuth or GitHub App per host app, so Habitat takes tokens instead. The
// token is sent as a bearer token to GitHub's API and its MCP server.
package github

import (
	"context"
	"errors"
	"slices"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "github.com"

// MCPURL is GitHub's MCP server
// (https://github.com/github/github-mcp-server).
const MCPURL = "https://api.githubcopilot.com/mcp/"

// tokenField is the form field of the personal access token.
const tokenField = "token"

// hosts are GitHub's API and its MCP server's host.
var hosts = []credentials.HostRule{"api.github.com", "api.githubcopilot.com"}

type provider struct{ helpers.APIKey }

// New returns the github.com provider.
func New() credentials.Provider {
	p := provider{helpers.APIKey{Header: "Authorization", Format: "Bearer %s"}}
	return credentials.Provider{
		ID:   ID,
		Name: "GitHub",
		Hosts: func(credentials.Params) ([]credentials.HostRule, error) {
			return slices.Clone(hosts), nil
		},
		MCPURL:     MCPURL,
		Authorizer: p,
		Form:       p,
	}
}

// Fields is one secret field, the token.
func (provider) Fields() []credentials.Field {
	return []credentials.Field{{Name: tokenField, Label: "Personal access token", Secret: true}}
}

// Submit stores the token.
func (provider) Submit(
	_ context.Context,
	values map[string]string,
	_ credentials.Client,
) (credentials.Credential, credentials.Params, error) {
	token := values[tokenField]
	if token == "" {
		return credentials.Credential{}, nil, errors.New("github: token is required")
	}
	return credentials.Credential{Data: []byte(token)}, nil, nil
}

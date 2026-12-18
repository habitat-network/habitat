// Package github is the credentials provider for GitHub, connected with a
// personal access token the member pastes: GitHub's MCP server needs an
// OAuth or GitHub App per host app, so Habitat takes tokens instead. The
// token is sent as a bearer token to GitHub's API and its MCP server.
package github

import (
	"slices"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "github.com"

// MCPURL is GitHub's MCP server
// (https://github.com/github/github-mcp-server).
const MCPURL = "https://api.githubcopilot.com/mcp/"

// hosts are GitHub's API and its MCP server's host.
var hosts = []credentials.HostRule{"api.github.com", "api.githubcopilot.com"}

// New returns the github.com provider.
func New() credentials.Provider {
	k := helpers.APIKey{Header: "Authorization", Format: "Bearer %s"}
	return credentials.Provider{
		ID:   ID,
		Name: "GitHub",
		Hosts: func(credentials.Params) ([]credentials.HostRule, error) {
			return slices.Clone(hosts), nil
		},
		MCPURL:     MCPURL,
		Authorizer: k,
		Form:       k,
	}
}

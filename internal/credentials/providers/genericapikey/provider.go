// Package genericapikey is the admin-configurable API key provider: one host
// per connection, key sent in the header its params "header" and "format"
// name (see helpers.APIKey).
package genericapikey

import (
	"context"
	"errors"
	"net"
	"strings"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "generic-api-key"

type provider struct{ helpers.APIKey }

// New returns the generic-api-key provider.
func New() credentials.Provider {
	p := provider{}
	return credentials.Provider{ID: ID, Private: true, Hosts: p.Hosts, Authorizer: p, Form: p}
}

// Fields adds the host to the API key field.
func (p provider) Fields() []credentials.Field {
	return append(
		[]credentials.Field{{Name: "host", Label: "API host (e.g. api.example.com)"}},
		p.APIKey.Fields()...)
}

// Submit validates the host and stores it in the params.
func (p provider) Submit(
	ctx context.Context,
	values map[string]string,
	in credentials.Client,
) (credentials.Credential, credentials.Params, error) {
	host := values["host"]
	if err := validateHost(host); err != nil {
		return credentials.Credential{}, nil, err
	}
	cred, _, err := p.APIKey.Submit(ctx, values, in)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	return cred, credentials.Params{"host": host}, nil
}

// Hosts is the single exact host of the connection.
func (provider) Hosts(params credentials.Params) ([]credentials.HostRule, error) {
	host := params["host"]
	if err := validateHost(host); err != nil {
		return nil, err
	}
	return []credentials.HostRule{credentials.HostRule(host)}, nil
}

// validateHost accepts only a bare hostname: no scheme, path, port, wildcard
// or IP literal.
func validateHost(host string) error {
	if host == "" {
		return errors.New("host is required")
	}
	if net.ParseIP(host) != nil {
		return errors.New("host must be a name, not an IP address")
	}
	if len(host) > 253 {
		return errors.New("host is too long")
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("host is not a valid hostname")
		}
		for _, r := range label {
			alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
			if !alnum && r != '-' {
				return errors.New("host must be a bare hostname")
			}
		}
	}
	return nil
}

package helpers

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/habitat-network/habitat/internal/credentials"
)

// BaseURLParam is the connection param naming an API's base URL.
const BaseURLParam = "baseUrl"

// BaseURLHosts is the host rules for the connection's "baseUrl" param, or for
// defaultHost when it is unset. With no baseUrl and no defaultHost it is an
// error. The rules are the URL's hostname (HostRule.Matches ignores the port);
// an IPv6 literal also gets its bracketed form, which is how a request URL
// without a port spells it. Private and loopback hosts are allowed: only
// internal consumers use these connections.
func BaseURLHosts(params credentials.Params, defaultHost string) ([]credentials.HostRule, error) {
	raw := params[BaseURLParam]
	if raw == "" {
		if defaultHost == "" {
			return nil, errors.New("base URL is required")
		}
		return []credentials.HostRule{credentials.HostRule(defaultHost)}, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil {
		return nil, errors.New("base URL must be an absolute http or https URL")
	}
	host := u.Hostname()
	rules := []credentials.HostRule{credentials.HostRule(host)}
	if strings.Contains(host, ":") {
		rules = append(rules, credentials.HostRule("["+host+"]"))
	}
	return rules, nil
}

// BaseURLAPIKey is an APIKey for an API that has a default host and may be
// reached through another base URL, kept in the connection's "baseUrl" param.
type BaseURLAPIKey struct {
	APIKey
	DefaultHost string
}

// Hosts is the host of the baseUrl param, or DefaultHost.
func (b BaseURLAPIKey) Hosts(params, _ credentials.Params) ([]credentials.HostRule, error) {
	return BaseURLHosts(params, b.DefaultHost)
}

// Fields adds an optional base URL to the API key field.
func (b BaseURLAPIKey) Fields() []credentials.Field {
	return append(b.APIKey.Fields(),
		credentials.Field{Name: BaseURLParam, Label: "Base URL (optional)", Optional: true})
}

// Submit stores the key, and the base URL in the params when one is given.
func (b BaseURLAPIKey) Submit(
	ctx context.Context,
	values map[string]string,
	in credentials.IntegrationConfig,
) (credentials.Credential, credentials.Params, error) {
	var params credentials.Params
	if v := values[BaseURLParam]; v != "" {
		params = credentials.Params{BaseURLParam: v}
	}
	if _, err := b.Hosts(params, nil); err != nil {
		return credentials.Credential{}, nil, err
	}
	cred, _, err := b.APIKey.Submit(ctx, values, in)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	return cred, params, nil
}

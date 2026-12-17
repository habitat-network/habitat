package helpers

import (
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

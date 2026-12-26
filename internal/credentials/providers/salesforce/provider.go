// Package salesforce is the credentials provider for Salesforce, connected
// through Habitat's or the org's "salesforce" external client app with the
// OAuth 2 web server flow
// (https://help.salesforce.com/s/articleView?id=xcloud.remoteaccess_oauth_web_server_flow.htm).
//
// A connection acts as the person who signed in and reads what they can read
// in Salesforce. Each Salesforce org has its own API host, the instance URL
// its token response names: the connection keeps it in InstanceURLParam and
// may be sent nowhere else. A connection's Account is the person's Salesforce
// username.
package salesforce

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "salesforce.com"

// App is the OAuth app Salesforce connections sign in through.
const App credentials.AppID = "salesforce"

// DefaultHost signs in to production orgs.
const DefaultHost = "login.salesforce.com"

// Params a connection keeps, besides credentials.AccountParam and
// credentials.LoginHostParam: the host to sign in at instead of
// login.salesforce.com, which is test.salesforce.com for a sandbox, or an
// org's My Domain.
const (
	// InstanceURLParam is the base URL of the org's API, without a trailing
	// slash.
	InstanceURLParam = "instanceUrl"
	// OrgIDParam is the Salesforce org's ID (00D…).
	OrgIDParam = "salesforceOrgId"
)

// tokenLifetime is when a token is taken to expire. Salesforce does not say:
// its token response has no expires_in, and the org's session settings decide.
// The store refreshes only a credential that expires, early or on a 401, so
// one must be set. An hour is under Salesforce's default session of two; a
// shorter session ends in a 401, which refreshes too.
const tokenLifetime = time.Hour

// maxResponseBytes bounds a response read.
const maxResponseBytes = 1 << 20

var scopes = []string{"api", "refresh_token", "openid"}

// ErrHost is returned (wrapped) for a login host or instance URL that is not
// Salesforce's.
var ErrHost = errors.New("salesforce: not a Salesforce host")

// salesforceHost matches the hosts under Salesforce's own domains, those of
// its government cloud among them.
var salesforceHost = regexp.MustCompile(`^([a-z0-9-]+\.)+salesforce\.(com|mil)$`)

// Config is where Salesforce is and what time it is.
type Config struct {
	// Host serves the sign-in pages and token endpoint of connections that
	// name no credentials.LoginHostParam: login.salesforce.com (the default),
	// or a fake in a test bed, which is then also accepted as an instance.
	Host string
	// Now defaults to time.Now.
	Now func() time.Time
}

// New returns the salesforce.com provider.
func New(cfg Config) credentials.Provider {
	if cfg.Host == "" {
		cfg.Host = DefaultHost
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	c := connector{host: cfg.Host, now: cfg.Now}
	return credentials.Provider{
		ID:   ID,
		Name: "Salesforce",
		App:  App,
		// A member's connection reads what they can read in Salesforce, which
		// is how the connector learns who reads what.
		Shareable: true,
		Hosts: func(p credentials.Params) ([]credentials.HostRule, error) {
			u, err := c.instance(p)
			if err != nil {
				return nil, err
			}
			return []credentials.HostRule{credentials.HostRule(u.Hostname())}, nil
		},
		Authorizer:   helpers.OAuth2{},
		Redirect:     c,
		ClientForm:   helpers.OAuth2ClientForm{},
		Refresher:    c,
		AfterConnect: c,
		CheckLoginHost: func(host string) error {
			_, err := c.loginHost(credentials.Params{credentials.LoginHostParam: host})
			return err
		},
	}
}

type connector struct {
	host string
	now  func() time.Time
}

// oauth is the web server flow at host.
func (c connector) oauth(host string) helpers.OAuth2 {
	return helpers.OAuth2{
		AuthURL:   "https://" + host + "/services/oauth2/authorize",
		TokenURL:  "https://" + host + "/services/oauth2/token",
		Scopes:    scopes,
		AuthStyle: oauth2.AuthStyleInParams,
		PKCE:      true,
		TokenParams: func(tok *oauth2.Token) credentials.Params {
			params := credentials.Params{}
			if s, ok := tok.Extra("instance_url").(string); ok {
				params[InstanceURLParam] = strings.TrimSuffix(s, "/")
			}
			if s, ok := tok.Extra("id").(string); ok {
				if org := orgID(s); org != "" {
					params[OrgIDParam] = org
				}
			}
			return params
		},
	}
}

// orgID is the org an identity URL (https://…/id/<org>/<user>) names, or "".
func orgID(identity string) string {
	_, rest, ok := strings.Cut(identity, "/id/")
	if !ok {
		return ""
	}
	org, _, _ := strings.Cut(rest, "/")
	return org
}

// loginHost is where the connection signs in.
func (c connector) loginHost(p credentials.Params) (string, error) {
	host := strings.ToLower(p[credentials.LoginHostParam])
	if host == "" {
		return c.host, nil
	}
	if !salesforceHost.MatchString(host) {
		return "", fmt.Errorf("login host %q: %w", host, ErrHost)
	}
	return host, nil
}

// instance is the connection's API.
func (c connector) instance(p credentials.Params) (*url.URL, error) {
	raw := p[InstanceURLParam]
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil ||
		(u.Host != c.host && !salesforceHost.MatchString(strings.ToLower(u.Host))) {
		return nil, fmt.Errorf("instance URL %q: %w", raw, ErrHost)
	}
	return u, nil
}

// Begin sends the person to Salesforce to sign in.
func (c connector) Begin(ctx context.Context, in credentials.BeginInput) (string, []byte, error) {
	host, err := c.loginHost(in.Params)
	if err != nil {
		return "", nil, err
	}
	return c.oauth(host).Begin(ctx, in)
}

// Complete exchanges the callback's code.
func (c connector) Complete(
	ctx context.Context,
	in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	host, err := c.loginHost(in.Params)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	cred, params, err := c.oauth(host).Complete(ctx, in)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	if _, err := c.instance(params); err != nil {
		return credentials.Credential{}, nil, err
	}
	return c.expiring(cred), params, nil
}

// Refresh exchanges the refresh token at the org's own host, which serves
// production orgs and sandboxes alike.
func (c connector) Refresh(
	ctx context.Context,
	hc *http.Client,
	src credentials.Source,
) (credentials.Credential, error) {
	u, err := c.instance(src.Params)
	if err != nil {
		return credentials.Credential{}, err
	}
	cred, err := c.oauth(u.Host).Refresh(ctx, hc, src)
	if err != nil {
		return credentials.Credential{}, err
	}
	return c.expiring(cred), nil
}

// expiring is cred with an expiry; see tokenLifetime.
func (c connector) expiring(cred credentials.Credential) credentials.Credential {
	if cred.ExpiresAt.IsZero() {
		cred.ExpiresAt = c.now().Add(tokenLifetime)
	}
	return cred
}

// AfterConnect reads the person's username from the org's userinfo endpoint.
func (c connector) AfterConnect(
	ctx context.Context,
	client *http.Client,
	params credentials.Params,
) (credentials.Params, error) {
	u, err := c.instance(params)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, "https://"+u.Host+"/services/oauth2/userinfo", http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("salesforce: build userinfo request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("salesforce: userinfo: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("salesforce: userinfo: status %d", resp.StatusCode)
	}
	var info struct {
		Username string `json:"preferred_username"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).
		Decode(&info); err != nil {
		return nil, fmt.Errorf("salesforce: decode userinfo: %w", err)
	}
	out := maps.Clone(params)
	if info.Username != "" {
		out[credentials.AccountParam] = info.Username
	}
	return out, nil
}

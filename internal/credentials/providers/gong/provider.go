// Package gong is the credentials provider for Gong, connected through
// Habitat's or the org's "gong" OAuth integration
// (https://help.gong.io/docs/create-an-app-for-gong).
//
// A Gong tech admin approves the integration once for the whole company, and
// the token reads the company's data its scopes cover, whoever may see it in
// Gong. So only the org connects Gong, never a member. Each company has its
// own API host, which the token response names: the connection keeps it in
// helpers.BaseURLParam and may be sent nowhere else. A connection's Account is
// that host's first label, such as "us-12345": Gong's API names the company
// nowhere.
package gong

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "gong.io"

// App is the OAuth app Gong connections sign in through.
const App credentials.AppID = "gong"

// DefaultHost serves Gong's OAuth pages and token endpoint.
const DefaultHost = "app.gong.io"

// scopes read what the network.habitat.connector.gong records hold and who
// may see calls in Gong. The integration must be registered with all of them.
var scopes = []string{
	"api:calls:read:basic",
	"api:calls:read:extensive",
	"api:calls:read:transcript",
	"api:call-outcomes:read",
	"api:call-user-access:read",
	"api:permission-profile:read",
	"api:users:read",
	"api:workspaces:read",
	"api:library:read",
	"api:settings:scorecards:read",
	"api:settings:trackers:read",
	"api:ai-briefer:read",
	"api:stats:interaction",
	"api:stats:scorecards",
	"api:stats:user-actions",
	"api:stats:user-actions:detailed",
	"api:coaching:read",
	"api:flows:read",
	"api:tasks:read",
	"api:targets:read",
	"api:crm:integrations:read",
	"api:crm:schema",
	"api:crm:get-objects",
	"api:logs:read",
}

var (
	// ErrMember is returned when a member starts a connection.
	ErrMember = errors.New("gong: only the organization connects Gong")
	// ErrBaseURL is returned (wrapped) for an API base URL that is not Gong's.
	ErrBaseURL = errors.New("gong: not a Gong API base URL")
)

// apiHost matches companies' API hosts, such as us-12345.api.gong.io.
var apiHost = regexp.MustCompile(`^[a-z0-9-]+\.api\.gong\.io$`)

// Config is where Gong is.
type Config struct {
	// Host serves the OAuth pages and token endpoint: app.gong.io (the
	// default), or a fake in a test bed, which is then also accepted as a
	// company's API host.
	Host string
}

// New returns the gong.io provider.
func New(cfg Config) credentials.Provider {
	if cfg.Host == "" {
		cfg.Host = DefaultHost
	}
	c := connector{host: cfg.Host, OAuth2: helpers.OAuth2{
		AuthURL:   "https://" + cfg.Host + "/oauth2/authorize",
		TokenURL:  "https://" + cfg.Host + "/oauth2/generate-customer-token",
		Scopes:    scopes,
		AuthStyle: oauth2.AuthStyleInHeader,
		TokenParams: func(tok *oauth2.Token) credentials.Params {
			base, ok := tok.Extra("api_base_url_for_customer").(string)
			if !ok {
				return nil
			}
			return credentials.Params{helpers.BaseURLParam: strings.TrimSuffix(base, "/")}
		},
	}}
	return credentials.Provider{
		ID:   ID,
		Name: "Gong",
		App:  App,
		Hosts: func(p credentials.Params) ([]credentials.HostRule, error) {
			u, err := c.baseURL(p)
			if err != nil {
				return nil, err
			}
			return []credentials.HostRule{credentials.HostRule(u.Hostname())}, nil
		},
		Authorizer: c,
		Redirect:   c,
		ClientForm: helpers.OAuth2ClientForm{},
		Refresher:  c,
	}
}

type connector struct {
	helpers.OAuth2
	host string
}

// baseURL is the company's API.
func (c connector) baseURL(p credentials.Params) (*url.URL, error) {
	raw := p[helpers.BaseURLParam]
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil ||
		(u.Host != c.host && !apiHost.MatchString(strings.ToLower(u.Host))) {
		return nil, fmt.Errorf("base URL %q: %w", raw, ErrBaseURL)
	}
	return u, nil
}

// Begin sends a tech admin to approve the integration.
func (c connector) Begin(ctx context.Context, in credentials.BeginInput) (string, []byte, error) {
	if in.Member != "" {
		return "", nil, ErrMember
	}
	return c.OAuth2.Begin(ctx, in)
}

// Complete exchanges the callback's code.
func (c connector) Complete(
	ctx context.Context,
	in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	cred, params, err := c.OAuth2.Complete(ctx, in)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	u, err := c.baseURL(params)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	params[credentials.AccountParam], _, _ = strings.Cut(u.Hostname(), ".")
	return cred, params, nil
}

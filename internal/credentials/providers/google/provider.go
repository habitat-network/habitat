// Package google holds the credentials providers for Google's account products
// (Drive, Calendar, Gmail and Cloud). Each is its own provider, connected
// through Habitat's or the org's "google" OAuth client with Google's OAuth 2
// authorization code flow, and its connection holds that product's tokens.
// A connection's Account is the signed-in Google account's email.
package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"

	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// App is the OAuth app every Google product signs in through.
const App credentials.AppID = "google"

// The Google product providers.
const (
	Drive    credentials.ProviderID = "drive.google.com"
	Calendar credentials.ProviderID = "calendar.google.com"
	Mail     credentials.ProviderID = "mail.google.com"
	Cloud    credentials.ProviderID = "cloud.google.com"
)

// The products' MCP servers.
const (
	DriveMCPURL    = "https://drivemcp.googleapis.com/mcp/v1"
	CalendarMCPURL = "https://calendarmcp.googleapis.com/mcp/v1"
	MailMCPURL     = "https://gmailmcp.googleapis.com/mcp/v1"
	CloudMCPURL    = "https://cloudcli.googleapis.com/mcp"
)

// Google's OAuth 2 endpoints
// (https://developers.google.com/identity/protocols/oauth2/web-server).
const (
	authURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	tokenURL = "https://oauth2.googleapis.com/token"
)

// userinfoURL is Google's OpenID Connect userinfo endpoint
// (https://accounts.google.com/.well-known/openid-configuration).
const (
	userinfoHost = "openidconnect.googleapis.com"
	userinfoURL  = "https://" + userinfoHost + "/v1/userinfo"
)

// identityScopes are asked for with every product so AfterConnect can read
// the signed-in account's email.
var identityScopes = []string{"openid", "email"}

// authParams make Google issue a refresh token on every connect: it only
// does on the first consent unless consent is forced. The mcp provider sends
// the same.
var authParams = map[string]string{"access_type": "offline", "prompt": "consent"}

// product is one Google product. Its scopes, besides identityScopes, are
// for an org connection and for a member's.
type product struct {
	id                      credentials.ProviderID
	name                    string
	orgScopes, memberScopes []string
	hosts                   []credentials.HostRule
	mcpURL                  string
}

// products are Google's products. Scopes are the ones each product's MCP
// server documents, which also cover its API; org and member connections
// ask for the same ones. Hosts are the product's API and MCP hosts.
var products = []product{
	// https://developers.google.com/workspace/drive/api/guides/configure-mcp-server
	{
		id:   Drive,
		name: "Google Drive",
		orgScopes: []string{
			"https://www.googleapis.com/auth/drive.readonly",
			"https://www.googleapis.com/auth/drive.file",
		},
		hosts:  []credentials.HostRule{"www.googleapis.com", "drivemcp.googleapis.com"},
		mcpURL: DriveMCPURL,
	},
	// https://developers.google.com/workspace/calendar/api/guides/configure-mcp-server
	{
		id:   Calendar,
		name: "Google Calendar",
		orgScopes: []string{
			"https://www.googleapis.com/auth/calendar.calendarlist.readonly",
			"https://www.googleapis.com/auth/calendar.events.freebusy",
			"https://www.googleapis.com/auth/calendar.events.readonly",
			"https://www.googleapis.com/auth/calendar.events",
		},
		hosts:  []credentials.HostRule{"www.googleapis.com", "calendarmcp.googleapis.com"},
		mcpURL: CalendarMCPURL,
	},
	// https://developers.google.com/workspace/gmail/api/guides/configure-mcp-server
	// gmail.settings.basic, which only its create_filter tool needs, is left
	// out.
	{
		id:   Mail,
		name: "Gmail",
		orgScopes: []string{
			"https://www.googleapis.com/auth/gmail.readonly",
			"https://www.googleapis.com/auth/gmail.compose",
			"https://www.googleapis.com/auth/gmail.modify",
		},
		hosts:  []credentials.HostRule{"gmail.googleapis.com", "gmailmcp.googleapis.com"},
		mcpURL: MailMCPURL,
	},
	// https://docs.cloud.google.com/sdk/use-gcloud-mcp: the server's one
	// scope, and its one host.
	{
		id:        Cloud,
		name:      "Google Cloud",
		orgScopes: []string{"https://www.googleapis.com/auth/cloud-platform"},
		hosts:     []credentials.HostRule{"cloudcli.googleapis.com"},
		mcpURL:    CloudMCPURL,
	},
}

// Providers returns one provider per Google product.
func Providers() []credentials.Provider {
	out := make([]credentials.Provider, 0, len(products))
	for _, p := range products {
		out = append(out, newProvider(p))
	}
	return out
}

func newProvider(p product) credentials.Provider {
	member := p.memberScopes
	if member == nil {
		member = p.orgScopes
	}
	c := connector{org: oauth(p.orgScopes), member: oauth(member)}
	// Tokens are refreshed, exported and sent the same way whoever owns
	// them; only Begin differs.
	tokens := c.org
	hosts := append([]credentials.HostRule{userinfoHost}, p.hosts...)
	return credentials.Provider{
		ID:   p.id,
		Name: p.name,
		App:  App,
		Hosts: func(credentials.Params) ([]credentials.HostRule, error) {
			return slices.Clone(hosts), nil
		},
		MCPURL:       p.mcpURL,
		Authorizer:   tokens,
		Redirect:     c,
		Refresher:    tokens,
		Exporter:     tokens,
		AfterConnect: accountHook{},
	}
}

func oauth(scopes []string) helpers.OAuth2 {
	return helpers.OAuth2{
		AuthURL:    authURL,
		TokenURL:   tokenURL,
		Scopes:     append(append([]string{}, identityScopes...), scopes...),
		AuthStyle:  oauth2.AuthStyleInParams,
		AuthParams: authParams,
	}
}

// connector asks for the org scopes on an org connection and the member
// scopes on a member's.
type connector struct{ org, member helpers.OAuth2 }

func (c connector) Begin(ctx context.Context, in credentials.BeginInput) (string, []byte, error) {
	if in.Member != "" {
		return c.member.Begin(ctx, in)
	}
	return c.org.Begin(ctx, in)
}

// Complete exchanges the code. The token request carries no scopes, so it
// is the same for either owner.
func (c connector) Complete(
	ctx context.Context,
	in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	return c.org.Complete(ctx, in)
}

// maxUserinfoBytes bounds the userinfo response read.
const maxUserinfoBytes = 1 << 20

// ErrNoEmail is returned when Google's userinfo has no verified email.
var ErrNoEmail = errors.New("google: account has no verified email")

// accountHook sets credentials.AccountParam to the signed-in account's
// email, read from Google's userinfo endpoint with the new token.
type accountHook struct{}

func (accountHook) AfterConnect(
	ctx context.Context,
	client *http.Client,
	params credentials.Params,
) (credentials.Params, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userinfoURL, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("google: build userinfo request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("google: userinfo: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("google: userinfo: status %d", resp.StatusCode)
	}
	var info struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
	}
	body := io.LimitReader(resp.Body, maxUserinfoBytes)
	if err := json.NewDecoder(body).Decode(&info); err != nil {
		return nil, fmt.Errorf("google: decode userinfo: %w", err)
	}
	if info.Email == "" || !info.EmailVerified {
		return nil, ErrNoEmail
	}
	out := maps.Clone(params)
	if out == nil {
		out = credentials.Params{}
	}
	out[credentials.AccountParam] = info.Email
	return out, nil
}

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
// asked for by org and member connections alike. With Config.Directory an
// org's connection also asks for directoryScopes.
type product struct {
	id              credentials.ProviderID
	name            string
	scopes          []string
	directoryScopes []string
	hosts           []credentials.HostRule
	mcpURL          string
}

// products are Google's products. Scopes are the ones each product's MCP
// server documents, which also cover its API. Hosts are the product's API
// and MCP hosts.
var products = []product{
	// https://developers.google.com/workspace/drive/api/guides/configure-mcp-server
	{
		id:   Drive,
		name: "Google Drive",
		scopes: []string{
			"https://www.googleapis.com/auth/drive.readonly",
			"https://www.googleapis.com/auth/drive.file",
		},
		// A connector reads the domain's users and its groups' members, from
		// the Directory API, to map Drive's sharing to members.
		directoryScopes: []string{
			"https://www.googleapis.com/auth/admin.directory.group.member.readonly",
			"https://www.googleapis.com/auth/admin.directory.user.readonly",
		},
		hosts:  []credentials.HostRule{"www.googleapis.com", "drivemcp.googleapis.com"},
		mcpURL: DriveMCPURL,
	},
	// https://developers.google.com/workspace/calendar/api/guides/configure-mcp-server
	{
		id:   Calendar,
		name: "Google Calendar",
		scopes: []string{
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
		scopes: []string{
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
		id:     Cloud,
		name:   "Google Cloud",
		scopes: []string{"https://www.googleapis.com/auth/cloud-platform"},
		hosts:  []credentials.HostRule{"cloudcli.googleapis.com"},
		mcpURL: CloudMCPURL,
	},
}

// Config is where Google is and what is asked of it.
type Config struct {
	// Directory has an org's Drive connection also read its domain's users and
	// groups, which connectors need. Only a Workspace admin can agree to that,
	// and the OAuth client must be set up for it: the Admin SDK API enabled, and
	// the scopes on its consent screen. Otherwise Google warns people or refuses
	// them, so it is off unless Drive's connector is used.
	Directory bool
	// Host, if set, serves Google's OAuth pages, token endpoint, userinfo
	// and every product's API: a fake Google in a test bed. Empty is
	// Google's own hosts.
	Host string
}

// endpoints are where a provider signs in and reads the account.
type endpoints struct{ auth, token, userinfo string }

func (c Config) endpoints() endpoints {
	if c.Host == "" {
		return endpoints{auth: authURL, token: tokenURL, userinfo: userinfoURL}
	}
	return endpoints{
		auth:     "https://" + c.Host + "/o/oauth2/v2/auth",
		token:    "https://" + c.Host + "/token",
		userinfo: "https://" + c.Host + "/v1/userinfo",
	}
}

// Providers returns one provider per Google product.
func Providers(cfg Config) []credentials.Provider {
	out := make([]credentials.Provider, 0, len(products))
	for _, p := range products {
		out = append(out, newProvider(p, cfg))
	}
	return out
}

func newProvider(p product, cfg Config) credentials.Provider {
	org := p.scopes
	if cfg.Directory {
		org = slices.Concat(p.scopes, p.directoryScopes)
	}
	ep := cfg.endpoints()
	c := connector{org: oauth(ep, org), member: oauth(ep, p.scopes)}
	// Tokens are refreshed, exported and sent the same way whoever owns
	// them; only Begin differs.
	tokens := c.org
	hosts := append([]credentials.HostRule{userinfoHost}, p.hosts...)
	mcpURL := p.mcpURL
	if cfg.Host != "" {
		// A fake Google serves the APIs; it has no MCP server.
		hosts, mcpURL = []credentials.HostRule{credentials.HostRule(cfg.Host)}, ""
	}
	return credentials.Provider{
		ID:   p.id,
		Name: p.name,
		App:  App,
		Hosts: func(credentials.Params) ([]credentials.HostRule, error) {
			return slices.Clone(hosts), nil
		},
		MCPURL:       mcpURL,
		Authorizer:   tokens,
		Redirect:     c,
		ClientForm:   helpers.OAuth2ClientForm{},
		Refresher:    tokens,
		Exporter:     tokens,
		AfterConnect: accountHook{url: ep.userinfo},
	}
}

func oauth(ep endpoints, scopes []string) helpers.OAuth2 {
	return helpers.OAuth2{
		AuthURL:    ep.auth,
		TokenURL:   ep.token,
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
// email, read from Google's userinfo endpoint (url) with the new token.
type accountHook struct{ url string }

func (h accountHook) AfterConnect(
	ctx context.Context,
	client *http.Client,
	params credentials.Params,
) (credentials.Params, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url, http.NoBody)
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

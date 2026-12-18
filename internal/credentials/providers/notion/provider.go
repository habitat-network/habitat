// Package notion is the credentials provider for Notion, connected through
// Habitat's or the org's "notion" public integration with Notion's OAuth
// (https://developers.notion.com/docs/authorization).
//
// Notion's OAuth has no scopes: in Notion's page picker the person chooses
// the pages and databases the token reaches. Each connection is one person's
// token, whether the org's or a member's, so the provider is Shareable: a
// member may let the org's connectors read with it. The token is sent as a
// bearer token. A connection's Account is the person's email, when Notion
// gives it.
package notion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "notion.com"

// App is the OAuth app Notion connections sign in through.
const App credentials.AppID = "notion"

// DefaultHost serves Notion's OAuth pages and its API.
const DefaultHost = "api.notion.com"

// APIVersion is the Notion-Version pear sends.
const APIVersion = "2026-12-01"

// Params a connection keeps, besides credentials.AccountParam.
const (
	paramWorkspaceID   = "workspaceId"
	paramWorkspaceName = "workspaceName"
	paramBotID         = "botId"
)

// maxResponseBytes bounds a response read.
const maxResponseBytes = 1 << 20

// Config is where Notion is and what time it is.
type Config struct {
	// Host serves the OAuth pages, the token endpoint and the API:
	// api.notion.com (the default), or a fake in a test bed.
	Host string
	// Now defaults to time.Now.
	Now func() time.Time
}

// New returns the notion.com provider.
func New(cfg Config) credentials.Provider {
	if cfg.Host == "" {
		cfg.Host = DefaultHost
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	c := connector{host: cfg.Host, now: cfg.Now}
	hosts := []credentials.HostRule{credentials.HostRule(cfg.Host)}
	return credentials.Provider{
		ID:        ID,
		Name:      "Notion",
		App:       App,
		Shareable: true,
		Hosts: func(credentials.Params) ([]credentials.HostRule, error) {
			return slices.Clone(hosts), nil
		},
		Authorizer:   bearer{},
		Redirect:     c,
		Refresher:    c,
		AfterConnect: c,
	}
}

type connector struct {
	host string
	now  func() time.Time
}

func (c connector) tokenURL() string { return "https://" + c.host + "/v1/oauth/token" }

// Begin sends the person to Notion's page picker for a token of their own.
func (c connector) Begin(ctx context.Context, in credentials.BeginInput) (string, []byte, error) {
	o := helpers.OAuth2{
		AuthURL:    "https://" + c.host + "/v1/oauth/authorize",
		TokenURL:   c.tokenURL(),
		AuthParams: map[string]string{"owner": "user"},
	}
	return o.Begin(ctx, in)
}

// Complete exchanges the callback's code. The account is the person's email
// when the token response carries it; AfterConnect asks otherwise.
func (c connector) Complete(
	ctx context.Context,
	in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	if code := in.Callback.Get("error"); code != "" {
		if !credentials.ValidOAuth2ErrorCode(code) {
			code = "unrecognized"
		}
		return credentials.Credential{}, nil, &credentials.OAuth2Error{Code: code}
	}
	code := in.Callback.Get("code")
	if code == "" {
		return credentials.Credential{}, nil, errors.New("notion: callback has no code")
	}
	tok, err := c.exchange(ctx, in.HTTPClient, in.Client, map[string]string{
		"grant_type":   "authorization_code",
		"code":         code,
		"redirect_uri": in.RedirectURI,
	})
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	cred, err := c.credential(tok, "")
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	params := credentials.Params{}
	setParam(params, credentials.AccountParam, tok.Owner.User.Person.Email)
	setParam(params, paramWorkspaceID, tok.WorkspaceID)
	setParam(params, paramWorkspaceName, tok.WorkspaceName)
	setParam(params, paramBotID, tok.BotID)
	return cred, params, nil
}

func setParam(params credentials.Params, k, v string) {
	if v != "" {
		params[k] = v
	}
}

// Refresh exchanges the refresh token. One Notion refuses needs the person to
// connect again.
func (c connector) Refresh(
	ctx context.Context,
	hc *http.Client,
	src credentials.Source,
) (credentials.Credential, error) {
	old, err := helpers.DecodeOAuth2Token(src.Credential)
	if err != nil {
		return credentials.Credential{}, err
	}
	if old.RefreshToken == "" {
		return credentials.Credential{}, fmt.Errorf(
			"notion: no refresh token: %w", credentials.ErrReauthRequired)
	}
	tok, err := c.exchange(ctx, hc, src.Client, map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": old.RefreshToken,
	})
	if err != nil {
		var oe *credentials.OAuth2Error
		if errors.As(err, &oe) && oe.Code == "invalid_grant" {
			return credentials.Credential{}, fmt.Errorf(
				"%w: %w", credentials.ErrReauthRequired, err)
		}
		return credentials.Credential{}, err
	}
	return c.credential(tok, old.RefreshToken)
}

// tokenResponse is the part of Notion's token response pear keeps.
type tokenResponse struct {
	Error         string `json:"error"`
	AccessToken   string `json:"access_token"`
	RefreshToken  string `json:"refresh_token"`
	ExpiresIn     int64  `json:"expires_in"`
	BotID         string `json:"bot_id"`
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceName string `json:"workspace_name"`
	Owner         owner  `json:"owner"`
}

// owner is a bot's owner: for a public integration, the person who
// authorized it.
type owner struct {
	Type string `json:"type"`
	User struct {
		ID     string `json:"id"`
		Person struct {
			Email string `json:"email"`
		} `json:"person"`
	} `json:"user"`
}

// exchange posts body as JSON to the token endpoint with the client's
// credentials in HTTP Basic auth. Errors carry only Notion's error code,
// never the body.
func (c connector) exchange(
	ctx context.Context,
	hc *http.Client,
	client credentials.Client,
	body map[string]string,
) (tokenResponse, error) {
	secret, err := helpers.ClientSecret(client)
	if err != nil {
		return tokenResponse{}, err
	}
	b, err := json.Marshal(body)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("notion: encode token request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL(), bytes.NewReader(b))
	if err != nil {
		return tokenResponse{}, fmt.Errorf("notion: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Notion-Version", APIVersion)
	req.SetBasicAuth(client.ID, secret)
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return tokenResponse{}, helpers.ScrubOAuth2Error(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var tok tokenResponse
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&tok)
	if resp.StatusCode != http.StatusOK || tok.Error != "" {
		code := tok.Error
		if !credentials.ValidOAuth2ErrorCode(code) {
			code = ""
		}
		return tokenResponse{}, &credentials.OAuth2Error{Code: code, StatusCode: resp.StatusCode}
	}
	if decodeErr != nil {
		return tokenResponse{}, &credentials.OAuth2Error{StatusCode: resp.StatusCode}
	}
	if tok.AccessToken == "" {
		return tokenResponse{}, errors.New("notion: token response has no access token")
	}
	return tok, nil
}

// credential stores tok, keeping oldRefresh when tok has no refresh token.
// It expires only when Notion says so.
func (c connector) credential(tok tokenResponse, oldRefresh string) (credentials.Credential, error) {
	t := &oauth2.Token{
		AccessToken:  tok.AccessToken,
		TokenType:    "Bearer",
		RefreshToken: tok.RefreshToken,
	}
	if tok.ExpiresIn > 0 {
		t.Expiry = c.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	return helpers.OAuth2Credential(t, oldRefresh)
}

// AfterConnect reads the person's email from GET /v1/users/me (the bot,
// whose owner is the person) when Complete did not find it. Notion gives it
// only to integrations with the "user information with email" capability;
// without it the connection has no account.
func (c connector) AfterConnect(
	ctx context.Context,
	client *http.Client,
	params credentials.Params,
) (credentials.Params, error) {
	if params[credentials.AccountParam] != "" {
		return params, nil
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, "https://"+c.host+"/v1/users/me", http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("notion: build users/me request: %w", err)
	}
	req.Header.Set("Notion-Version", APIVersion)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("notion: users/me: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("notion: users/me: status %d", resp.StatusCode)
	}
	var me struct {
		Bot struct {
			Owner owner `json:"owner"`
		} `json:"bot"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&me); err != nil {
		return nil, fmt.Errorf("notion: decode users/me: %w", err)
	}
	out := maps.Clone(params)
	if out == nil {
		out = credentials.Params{}
	}
	setParam(out, credentials.AccountParam, me.Bot.Owner.User.Person.Email)
	return out, nil
}

// bearer sends the access token as a bearer token.
type bearer struct{}

func (bearer) Authorize(req *http.Request, src credentials.Source) error {
	tok, err := helpers.DecodeOAuth2Token(src.Credential)
	if err != nil {
		return err
	}
	if tok.AccessToken == "" {
		return errors.New("notion: credential has no access token")
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	return nil
}

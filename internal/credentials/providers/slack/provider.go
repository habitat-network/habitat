// Package slack is the credentials provider for Slack, connected through
// Habitat's or the org's "slack" app with Slack's OAuth v2 flows.
//
// An org connection installs the app in a workspace and holds its bot token;
// connectors use it, and Events API webhooks are verified with the app's
// signing secret. A member connection holds the member's user token, which
// is what Slack's MCP server takes. Either is sent as a bearer token. A
// connection's Account is the workspace's name.
//
// The client's Secrets hold helpers.ClientSecretKey and SigningSecretKey:
// the signing secret belongs to the Slack app, not to a workspace, so it
// lives with the client.
package slack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fxamacker/cbor/v2"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "slack.com"

// App is the OAuth app Slack connections sign in through.
const App credentials.AppID = "slack"

// MCPURL is Slack's MCP server, which takes a member connection's user token.
const MCPURL = "https://mcp.slack.com/mcp"

// DefaultHost is Slack's own host.
const DefaultHost = "slack.com"

// mcpHost is MCPURL's host.
const mcpHost = "mcp.slack.com"

// BotScopes are what a connector needs to mirror channels, their messages
// and members, and to match workspace users to members by email.
var BotScopes = []string{
	"channels:read", "channels:history", "groups:read", "groups:history",
	"users:read", "users:read.email",
}

// MemberScopes are the user scopes Slack's MCP server's tools need
// (https://docs.slack.dev/ai/slack-mcp-server/, checked 2026-12-18).
var MemberScopes = []string{
	"search:read.public", "search:read.private", "search:read.mpim", "search:read.im",
	"search:read.files", "search:read.users", "files:read", "emoji:read", "chat:write",
	"channels:history", "groups:history", "mpim:history", "im:history",
	"channels:read", "groups:read", "mpim:read", "im:read",
	"channels:write", "groups:write", "im:write", "mpim:write",
	"reactions:read", "reactions:write", "pins:read", "pins:write",
	"canvases:read", "canvases:write", "users:read", "users:read.email",
	"lists:read", "lists:write", "todos:read", "todos:write", "files:write",
}

// SigningSecretKey is the key of the app's signing secret in Client.Secrets,
// beside helpers.ClientSecretKey.
const SigningSecretKey = "signing_secret"

// Params a connection keeps, besides credentials.AccountParam.
const (
	paramTeamID    = "teamId"
	paramBotUserID = "botUserId"
	paramUserID    = "userId"
	// paramTokenKind is kindBot or kindUser: which endpoint refreshes it.
	paramTokenKind = "tokenKind"
)

// tokenKind is which of Slack's two flows a token came from.
type tokenKind string

const (
	kindBot  tokenKind = "bot"
	kindUser tokenKind = "user"
)

// maxSkew is how far a request's timestamp may be from now, as Slack
// recommends, so a captured request cannot be replayed later.
const maxSkew = 5 * time.Minute

// maxResponseBytes bounds a token response read.
const maxResponseBytes = 1 << 20

// Config is where Slack is and what time it is.
type Config struct {
	// Host serves both the OAuth pages and the Web API: slack.com (the
	// default), or a fake in a test bed.
	Host string
	// Now defaults to time.Now.
	Now func() time.Time
}

// New returns the slack.com provider.
func New(cfg Config) credentials.Provider {
	if cfg.Host == "" {
		cfg.Host = DefaultHost
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	c := connector{host: cfg.Host, now: cfg.Now}
	hosts := []credentials.HostRule{credentials.HostRule(cfg.Host), mcpHost}
	return credentials.Provider{
		ID:   ID,
		Name: "Slack",
		App:  App,
		Hosts: func(credentials.Params) ([]credentials.HostRule, error) {
			return slices.Clone(hosts), nil
		},
		MCPURL:     MCPURL,
		Authorizer: bearer{},
		Redirect:   c,
		ClientForm: helpers.OAuth2ClientForm{Extra: []credentials.Field{
			{Name: SigningSecretKey, Label: "Signing secret", Secret: true, Optional: true},
		}},
		// Tokens only expire, and so are only refreshed, when the app has
		// token rotation on.
		Refresher: c,
		Verifier:  verifier{now: cfg.Now},
		WebhookAccount: func(p credentials.Params) credentials.SourceAccountID {
			return credentials.SourceAccountID(p[paramTeamID])
		},
		WebhookEventAccount: eventAccount,
	}
}

// eventAccount is the workspace whose installation of the app an Events API
// request is for, or "". That is the one its authorizations name: team_id is
// where the event occurred, which in a channel shared with another company, or
// within an Enterprise organization, can be a workspace that has not installed
// the app, or that installed it for itself. An event about the app itself
// (app_uninstalled) has no authorizations, and there team_id is the workspace.
//
// Slack names one installation, also when several see the event, and sends it
// once. The others are only known to apps.event.authorizations.list, which
// takes a token of the app that pear doesn't have, so they are not told.
// (https://docs.slack.dev/apis/events-api, checked 2026-12-28.)
func eventAccount(body []byte) credentials.SourceAccountID {
	var event struct {
		TeamID         string `json:"team_id"`
		Authorizations []struct {
			TeamID string `json:"team_id"`
		} `json:"authorizations"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		return ""
	}
	if len(event.Authorizations) > 0 {
		return credentials.SourceAccountID(event.Authorizations[0].TeamID)
	}
	return credentials.SourceAccountID(event.TeamID)
}

// connector runs the bot flow for an org connection and the user flow for
// a member's.
type connector struct {
	host string
	now  func() time.Time
}

// flow is what Begin hands Complete: which flow it started.
type flow struct {
	Kind tokenKind `cbor:"kind"`
}

func (c connector) authURL(k tokenKind) string {
	if k == kindUser {
		return "https://" + c.host + "/oauth/v2_user/authorize"
	}
	return "https://" + c.host + "/oauth/v2/authorize"
}

func (c connector) tokenURL(k tokenKind) string {
	if k == kindUser {
		return "https://" + c.host + "/api/oauth.v2.user.access"
	}
	return "https://" + c.host + "/api/oauth.v2.access"
}

// Begin sends the org to the bot flow, with comma-separated BotScopes, and
// a member to the user flow, with space-separated MemberScopes.
func (c connector) Begin(_ context.Context, in credentials.BeginInput) (string, []byte, error) {
	k, scope := kindBot, strings.Join(BotScopes, ",")
	if in.Member != "" {
		k, scope = kindUser, strings.Join(MemberScopes, " ")
	}
	f, err := cbor.Marshal(flow{Kind: k})
	if err != nil {
		return "", nil, fmt.Errorf("slack: encode flow: %w", err)
	}
	q := url.Values{
		"response_type": {"code"},
		"client_id":     {in.Client.ID},
		"redirect_uri":  {in.RedirectURI},
		"state":         {in.State},
		"scope":         {scope},
	}
	return c.authURL(k) + "?" + q.Encode(), f, nil
}

// Complete exchanges the callback's code at the endpoint of the flow Begin
// started. The credential is the bot or user token; the account is the
// workspace's name.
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
		return credentials.Credential{}, nil, errors.New("slack: callback has no code")
	}
	var f flow
	if err := cbor.Unmarshal(in.Flow, &f); err != nil || (f.Kind != kindBot && f.Kind != kindUser) {
		return credentials.Credential{}, nil, errors.New("slack: flow has no token kind")
	}
	tok, err := c.exchange(ctx, in.HTTPClient, f.Kind, in.Client, url.Values{
		"code":         {code},
		"redirect_uri": {in.RedirectURI},
	})
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	cred, err := c.credential(tok, "")
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	params := credentials.Params{paramTokenKind: string(f.Kind)}
	setParam(params, credentials.AccountParam, tok.Team.Name)
	setParam(params, paramTeamID, tok.Team.ID)
	setParam(params, paramBotUserID, tok.BotUserID)
	setParam(params, paramUserID, tok.UserID)
	return cred, params, nil
}

func setParam(params credentials.Params, k, v string) {
	if v != "" {
		params[k] = v
	}
}

// Refresh exchanges a rotated token's refresh token. A token without one
// (the app has no token rotation), or one Slack refuses, needs reauthorizing.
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
			"slack: no refresh token: %w", credentials.ErrReauthRequired)
	}
	k := tokenKind(src.Params[paramTokenKind])
	if k != kindUser {
		k = kindBot
	}
	tok, err := c.exchange(ctx, hc, k, src.Client, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {old.RefreshToken},
	})
	if err != nil {
		var oe *credentials.OAuth2Error
		if errors.As(err, &oe) && reauthCodes[oe.Code] {
			return credentials.Credential{}, fmt.Errorf(
				"%w: %w", credentials.ErrReauthRequired, err)
		}
		return credentials.Credential{}, err
	}
	return c.credential(tok, old.RefreshToken)
}

// reauthCodes are Slack's errors for a refresh token that no longer works.
var reauthCodes = map[string]bool{"invalid_refresh_token": true, "invalid_grant": true}

// tokenResponse is the part of oauth.v2.access's and oauth.v2.user.access's
// answer that pear keeps. Slack answers errors with HTTP 200 and ok false;
// the member flow's endpoint may also answer as a standard RFC 6749 token
// endpoint, with no ok field at all.
type tokenResponse struct {
	OK           *bool  `json:"ok"`
	Error        string `json:"error"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	BotUserID    string `json:"bot_user_id"`
	UserID       string `json:"user_id"`
	Team         struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"team"`
}

// exchange posts form, with the client's credentials, to k's token
// endpoint. Errors carry only Slack's error code, never the body.
func (c connector) exchange(
	ctx context.Context,
	hc *http.Client,
	k tokenKind,
	client credentials.Client,
	form url.Values,
) (tokenResponse, error) {
	form.Set("client_id", client.ID)
	if secret := client.Secrets[helpers.ClientSecretKey]; secret != "" {
		form.Set("client_secret", secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL(k),
		strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, fmt.Errorf("slack: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return tokenResponse{}, helpers.ScrubOAuth2Error(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return tokenResponse{}, &credentials.OAuth2Error{StatusCode: resp.StatusCode}
	}
	var tok tokenResponse
	body := io.LimitReader(resp.Body, maxResponseBytes)
	if err := json.NewDecoder(body).Decode(&tok); err != nil {
		return tokenResponse{}, &credentials.OAuth2Error{StatusCode: resp.StatusCode}
	}
	if tok.Error != "" || (tok.OK != nil && !*tok.OK) {
		code := tok.Error
		if !credentials.ValidOAuth2ErrorCode(code) {
			code = ""
		}
		return tokenResponse{}, &credentials.OAuth2Error{Code: code, StatusCode: resp.StatusCode}
	}
	if tok.AccessToken == "" {
		return tokenResponse{}, errors.New("slack: token response has no access token")
	}
	return tok, nil
}

// credential stores tok, keeping oldRefresh when tok has no refresh token.
// It expires only when Slack says so (token rotation).
func (c connector) credential(
	tok tokenResponse,
	oldRefresh string,
) (credentials.Credential, error) {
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

// bearer sends the token as a bearer token, whatever type Slack reported:
// a bot install reports "bot", which is not an Authorization scheme.
type bearer struct{}

func (bearer) Authorize(req *http.Request, src credentials.Source) error {
	tok, err := helpers.DecodeOAuth2Token(src.Credential)
	if err != nil {
		return err
	}
	if tok.AccessToken == "" {
		return errors.New("slack: credential has no access token")
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	return nil
}

type verifier struct{ now func() time.Time }

// VerifyWebhook checks Slack's v0 request signature: HMAC-SHA256 under the
// app's signing secret of "v0:<timestamp>:<body>", with the timestamp
// within five minutes of now.
func (v verifier) VerifyWebhook(src credentials.Source, body []byte, headers http.Header) error {
	secret := src.Client.Secrets[SigningSecretKey]
	if secret == "" {
		return credentials.ErrInvalidSignature
	}
	ts := headers.Get("X-Slack-Request-Timestamp")
	sent, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return credentials.ErrInvalidSignature
	}
	if skew := v.now().Sub(time.Unix(sent, 0)); skew > maxSkew || skew < -maxSkew {
		return credentials.ErrInvalidSignature
	}
	got, ok := strings.CutPrefix(headers.Get("X-Slack-Signature"), "v0=")
	if !ok {
		return credentials.ErrInvalidSignature
	}
	sig, err := hex.DecodeString(got)
	if err != nil {
		return credentials.ErrInvalidSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "v0:%s:%s", ts, body)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return credentials.ErrInvalidSignature
	}
	return nil
}

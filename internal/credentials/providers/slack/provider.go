// Package slack is the credentials provider for a Slack workspace installed
// through a Slack app's OAuth v2 flow: the connection holds the workspace's
// bot token, sent as a bearer token to the Web API, and webhooks (the Events
// API) are verified with the app's signing secret.
//
// The integration secret is a CBOR map with "client_secret" and
// "signing_secret". The signing secret belongs to the Slack app, not to a
// workspace, so it lives with the integration.
package slack

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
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

// DefaultHost is Slack's own host.
const DefaultHost = "slack.com"

// BotScopes are what a connector needs to mirror channels, their messages
// and members, and to match workspace users to members by email.
var BotScopes = []string{
	"channels:read", "channels:history", "groups:read", "groups:history",
	"users:read", "users:read.email",
}

// signingSecretKey is the signing secret's key in the integration secret.
const signingSecretKey = "signing_secret"

// maxSkew is how far a request's timestamp may be from now, as Slack
// recommends, so a captured request cannot be replayed later.
const maxSkew = 5 * time.Minute

// Config is where Slack is and what time it is.
type Config struct {
	// Host serves both the OAuth pages and the Web API: slack.com, or a fake
	// in a test bed.
	Host string
	Now  func() time.Time
}

type provider struct {
	helpers.OAuth2
	host string
	now  func() time.Time
}

// New returns the slack provider.
func New(cfg Config) credentials.Provider {
	return provider{
		OAuth2: helpers.OAuth2{
			AuthURL:     "https://" + cfg.Host + "/oauth/v2/authorize",
			TokenURL:    "https://" + cfg.Host + "/api/oauth.v2.access",
			Scopes:      BotScopes,
			AuthStyle:   oauth2.AuthStyleInParams,
			TokenParams: tokenParams,
		},
		host: cfg.Host,
		now:  cfg.Now,
	}
}

func (provider) ID() credentials.ProviderID { return ID }

// Hosts is the Web API's host.
func (p provider) Hosts(_, _ credentials.Params) ([]credentials.HostRule, error) {
	return []credentials.HostRule{credentials.HostRule(p.host)}, nil
}

// Authorize sends the bot token as a bearer token. Slack's token response
// says token_type "bot", which is not an Authorization scheme.
func (p provider) Authorize(req *http.Request, src credentials.Source) error {
	tok, err := helpers.DecodeOAuth2Token(src.Credential)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	return nil
}

// tokenParams keeps which workspace and bot user the token is for.
func tokenParams(tok *oauth2.Token) credentials.Params {
	params := credentials.Params{}
	if team, ok := tok.Extra("team").(map[string]any); ok {
		if id, ok := team["id"].(string); ok {
			params["teamId"] = id
		}
		if name, ok := team["name"].(string); ok {
			params["teamName"] = name
		}
	}
	if bot, ok := tok.Extra("bot_user_id").(string); ok {
		params["botUserId"] = bot
	}
	return params
}

// VerifyWebhook checks Slack's v0 request signature: HMAC-SHA256 under the
// app's signing secret of "v0:<timestamp>:<body>", with the timestamp
// within five minutes of now.
func (p provider) VerifyWebhook(src credentials.Source, body []byte, headers http.Header) error {
	var secrets map[string]string
	if err := cbor.Unmarshal(src.Integration.Secret, &secrets); err != nil {
		return credentials.ErrInvalidSignature
	}
	secret := secrets[signingSecretKey]
	if secret == "" {
		return credentials.ErrInvalidSignature
	}
	ts := headers.Get("X-Slack-Request-Timestamp")
	sent, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return credentials.ErrInvalidSignature
	}
	if skew := p.now().Sub(time.Unix(sent, 0)); skew > maxSkew || skew < -maxSkew {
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

// EncodeSecret is the integration secret for a Slack app.
func EncodeSecret(clientSecret, signingSecret string) (credentials.IntegrationSecret, error) {
	b, err := cbor.Marshal(map[string]string{
		"client_secret": clientSecret, signingSecretKey: signingSecret,
	})
	if err != nil {
		return nil, fmt.Errorf("slack: encode integration secret: %w", err)
	}
	return b, nil
}

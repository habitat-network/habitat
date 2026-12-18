// Package drive is the credentials provider for a Google Workspace's Drive,
// connected through the org's own Google OAuth client (an internal app, so
// its restricted Drive scope needs no Google verification). The connection
// holds the authorizing admin's token: the connector sees what that admin
// sees in Drive, and reads group members through the Directory API.
//
// The integration secret is a CBOR map with "client_secret". Tokens expire
// within the hour and are refreshed with the offline refresh token.
//
// Both APIs are reached on www.googleapis.com (/drive/v3 and
// /admin/directory/v1), so the connection has the single host pear's
// proxy needs.
package drive

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID. google.com is Gemini's API keys.
const ID credentials.ProviderID = "drive.google.com"

// Google's own hosts.
const (
	accountsHost = "accounts.google.com"
	tokenHost    = "oauth2.googleapis.com"
	apiHost      = "www.googleapis.com"
)

// Scopes are what a connector needs to mirror Drive and its sharing: who
// the admin is, Drive read-only, the members of Google groups, and the
// domain's users, to link to members.
var Scopes = []string{
	"openid", "email",
	"https://www.googleapis.com/auth/drive.readonly",
	"https://www.googleapis.com/auth/admin.directory.group.member.readonly",
	"https://www.googleapis.com/auth/admin.directory.user.readonly",
}

// The connection's params, from the token response's ID token.
const (
	// AccountParam is the admin's email, lowercased.
	AccountParam = "account"
	// DomainParam is the admin's Workspace domain (the hd claim).
	DomainParam = "domain"
	// SubjectParam is the admin's Google account ID.
	SubjectParam = "subject"
)

// Config is where Google is.
type Config struct {
	// Host, if set, serves the OAuth pages, the token endpoint and the APIs:
	// a fake Google in a test bed. Unset means Google's own hosts.
	Host string
}

type provider struct {
	helpers.OAuth2
	api string
}

// New returns the drive provider.
func New(cfg Config) credentials.Provider {
	authURL := "https://" + accountsHost + "/o/oauth2/v2/auth"
	tokenURL := "https://" + tokenHost + "/token"
	api := apiHost
	if cfg.Host != "" {
		authURL = "https://" + cfg.Host + "/o/oauth2/v2/auth"
		tokenURL = "https://" + cfg.Host + "/token"
		api = cfg.Host
	}
	return provider{
		OAuth2: helpers.OAuth2{
			AuthURL:   authURL,
			TokenURL:  tokenURL,
			Scopes:    Scopes,
			AuthStyle: oauth2.AuthStyleInParams,
			// A refresh token comes only with offline access, and again on a
			// later consent only when consent is asked for.
			AuthParams:  map[string]string{"access_type": "offline", "prompt": "consent"},
			TokenParams: tokenParams,
		},
		api: api,
	}
}

func (provider) ID() credentials.ProviderID { return ID }

// Hosts is the APIs' host.
func (p provider) Hosts(_, _ credentials.Params) ([]credentials.HostRule, error) {
	return []credentials.HostRule{credentials.HostRule(p.api)}, nil
}

// tokenParams reads who authorized from the ID token. It came straight
// from the token endpoint over TLS, so its signature is not checked.
func tokenParams(tok *oauth2.Token) credentials.Params {
	params := credentials.Params{}
	raw, _ := tok.Extra("id_token").(string)
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return params
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return params
	}
	var claims struct {
		Email string `json:"email"`
		HD    string `json:"hd"`
		Sub   string `json:"sub"`
	}
	if json.Unmarshal(b, &claims) != nil {
		return params
	}
	if claims.Email != "" {
		params[AccountParam] = strings.ToLower(claims.Email)
	}
	if claims.HD != "" {
		params[DomainParam] = strings.ToLower(claims.HD)
	}
	if claims.Sub != "" {
		params[SubjectParam] = claims.Sub
	}
	return params
}

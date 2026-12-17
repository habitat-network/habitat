// Package github is the credentials provider for a GitHub organization (or
// account) that installed a GitHub App. The group registers its own app as
// an integration: the integration's client ID is the app's client ID, and
// its secret is a CBOR map holding the app's private key (private_key), its
// webhook secret (webhook_secret) and its slug (slug), which names the
// app's install page.
//
// Connecting sends the browser to the app's install page. GitHub sends it
// back to the app's Setup URL, pear's credential callback, with the
// installation's ID; pear then mints an installation access token with a
// JWT signed by the app's key. The token expires within the hour and is
// minted again on refresh, so the connection holds no long-lived token.
// Webhooks are verified with the app's webhook secret
// (X-Hub-Signature-256).
package github

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/golang-jwt/jwt/v5"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "github.com"

// GitHub's own hosts.
const (
	DefaultWebHost = "github.com"
	DefaultAPIHost = "api.github.com"
)

// The integration secret's fields.
const (
	PrivateKeyField    = "private_key"
	WebhookSecretField = "webhook_secret"
	SlugField          = "slug"
)

// The connection's params.
const (
	InstallationParam = "installationId"
	AccountParam      = "account"
	AccountTypeParam  = "accountType"
)

// jwtLifetime is how long an app JWT lasts; GitHub allows at most ten
// minutes. It is backdated a minute for clock drift, as GitHub advises.
const jwtLifetime = 9 * time.Minute

// Config is where GitHub is and what time it is.
type Config struct {
	// WebHost serves the app's install page: github.com, or a fake.
	WebHost string
	// APIHost serves the REST API: api.github.com, or a fake.
	APIHost string
	Now     func() time.Time
}

type provider struct {
	helpers.HMACWebhook
	web, api string
	now      func() time.Time
}

// New returns the github provider.
func New(cfg Config) credentials.Provider {
	return provider{
		HMACWebhook: helpers.HMACWebhook{
			Header: "X-Hub-Signature-256", Prefix: "sha256=", SecretField: WebhookSecretField,
		},
		web: cfg.WebHost,
		api: cfg.APIHost,
		now: cfg.Now,
	}
}

func (provider) ID() credentials.ProviderID { return ID }

// Hosts is the REST API's host.
func (p provider) Hosts(_, _ credentials.Params) ([]credentials.HostRule, error) {
	return []credentials.HostRule{credentials.HostRule(p.api)}, nil
}

// token is the credential's data.
type token struct {
	Token string `json:"token"`
}

// Authorize sends the installation token as a bearer token.
func (provider) Authorize(req *http.Request, src credentials.Source) error {
	var t token
	if err := json.Unmarshal(src.Credential.Data, &t); err != nil || t.Token == "" {
		return errors.New("github: credential holds no installation token")
	}
	req.Header.Set("Authorization", "Bearer "+t.Token)
	return nil
}

// Begin sends the browser to the app's install page, which returns to the
// app's Setup URL with state.
func (p provider) Begin(
	_ context.Context, in credentials.BeginInput,
) (string, []byte, error) {
	secrets, err := secretsOf(in.Integration)
	if err != nil {
		return "", nil, err
	}
	slug := secrets[SlugField]
	if slug == "" {
		return "", nil, errors.New("github: the integration names no app slug")
	}
	u := url.URL{
		Scheme:   "https",
		Host:     p.web,
		Path:     "/apps/" + url.PathEscape(slug) + "/installations/new",
		RawQuery: url.Values{"state": {in.State}}.Encode(),
	}
	return u.String(), nil, nil
}

// Complete reads the installation GitHub names and mints its first token,
// which also proves the installation is this app's.
func (p provider) Complete(
	ctx context.Context, in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	if action := in.Callback.Get("setup_action"); action != "install" && action != "update" {
		return credentials.Credential{}, nil,
			fmt.Errorf("github: installation not finished (setup_action %q)", action)
	}
	id := in.Callback.Get("installation_id")
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return credentials.Credential{}, nil, fmt.Errorf("github: bad installation_id %q", id)
	}
	var inst struct {
		Account struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"account"`
	}
	if err := p.appCall(ctx, in.Client, in.Integration, http.MethodGet,
		"/app/installations/"+id, &inst); err != nil {
		return credentials.Credential{}, nil, err
	}
	cred, err := p.mint(ctx, in.Client, in.Integration, id)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	return cred, credentials.Params{
		InstallationParam: id,
		AccountParam:      inst.Account.Login,
		AccountTypeParam:  inst.Account.Type,
	}, nil
}

// Refresh mints a new installation token. An installation that is gone
// needs the admin to install the app again.
func (p provider) Refresh(
	ctx context.Context, client *http.Client, src credentials.Source,
) (credentials.Credential, error) {
	return p.mint(ctx, client, src.Integration, src.Params[InstallationParam])
}

func (p provider) mint(
	ctx context.Context, client *http.Client, cfg credentials.IntegrationConfig, id string,
) (credentials.Credential, error) {
	if id == "" {
		return credentials.Credential{}, errors.New("github: connection names no installation")
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := p.appCall(ctx, client, cfg, http.MethodPost,
		"/app/installations/"+id+"/access_tokens", &out); err != nil {
		return credentials.Credential{}, err
	}
	if out.Token == "" {
		return credentials.Credential{}, errors.New("github: no token in the answer")
	}
	data, err := json.Marshal(token{Token: out.Token})
	if err != nil {
		return credentials.Credential{}, fmt.Errorf("github: encode token: %w", err)
	}
	return credentials.Credential{Data: data, ExpiresAt: out.ExpiresAt}, nil
}

// appCall calls the API as the app itself, with a JWT signed by its key.
// 404 means the installation is gone (ErrReauthRequired).
func (p provider) appCall(
	ctx context.Context,
	client *http.Client,
	cfg credentials.IntegrationConfig,
	method, path string,
	out any,
) error {
	signed, err := p.appJWT(cfg)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+p.api+path, nil)
	if err != nil {
		return fmt.Errorf("github: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+signed)
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("github: %s %s: %w", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("github: read %s: %w", path, err)
	}
	switch {
	case res.StatusCode == http.StatusNotFound:
		return fmt.Errorf("github: installation gone: %w", credentials.ErrReauthRequired)
	case res.StatusCode >= 300:
		return fmt.Errorf("github: %s %s: HTTP %d", method, path, res.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("github: decode %s: %w", path, err)
	}
	return nil
}

// appJWT is the app's JWT: issued by its client ID, signed RS256 by its key.
func (p provider) appJWT(cfg credentials.IntegrationConfig) (string, error) {
	secrets, err := secretsOf(cfg)
	if err != nil {
		return "", err
	}
	key, err := privateKey(secrets[PrivateKeyField])
	if err != nil {
		return "", err
	}
	now := p.now()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer:    cfg.ClientID,
		IssuedAt:  jwt.NewNumericDate(now.Add(-time.Minute)),
		ExpiresAt: jwt.NewNumericDate(now.Add(jwtLifetime)),
	}).SignedString(key)
	if err != nil {
		return "", fmt.Errorf("github: sign app JWT: %w", err)
	}
	return signed, nil
}

func privateKey(pemKey string) (*rsa.PrivateKey, error) {
	if pemKey == "" {
		return nil, errors.New("github: the integration holds no private key")
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(pemKey))
	if err != nil {
		return nil, fmt.Errorf("github: read private key: %w", err)
	}
	return key, nil
}

func secretsOf(cfg credentials.IntegrationConfig) (map[string]string, error) {
	var m map[string]string
	if len(cfg.Secret) == 0 {
		return map[string]string{}, nil
	}
	if err := cbor.Unmarshal(cfg.Secret, &m); err != nil {
		return nil, fmt.Errorf("github: read integration secret: %w", err)
	}
	return m, nil
}

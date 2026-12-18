// Package github is the credentials provider for GitHub. It connects two
// ways, by owner:
//
//   - An org installs a GitHub App, Habitat's or its own (the "github" app),
//     in its GitHub organization or account. Connecting sends the browser to
//     the app's install page; GitHub returns it to the app's Setup URL,
//     pear's credential callback, with the installation's ID. Pear then
//     mints an installation access token with a JWT signed by the app's
//     key. The token expires within the hour and is minted again on
//     refresh. Webhooks are verified with the app's webhook secret
//     (X-Hub-Signature-256). Connectors use these connections.
//   - A member pastes a personal access token: GitHub's MCP server needs an
//     OAuth or GitHub App per host app, so the MCP door takes tokens.
//
// Either way the connection holds a token, sent as a bearer token to
// GitHub's API and its MCP server.
//
// The app's client ID is the GitHub App's client ID, and its secret is a
// CBOR map holding the app's private key, webhook secret and slug (see
// [AppSecret]).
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

// App is the GitHub App an org connection installs.
const App credentials.AppID = "github"

// MCPURL is GitHub's MCP server
// (https://github.com/github/github-mcp-server).
const MCPURL = "https://api.githubcopilot.com/mcp/"

// GitHub's own hosts.
const (
	DefaultWebHost = "github.com"
	DefaultAPIHost = "api.github.com"
	mcpHost        = "api.githubcopilot.com"
)

// Keys of the app secret's CBOR map.
const (
	privateKeyKey    = "private_key"
	webhookSecretKey = "webhook_secret"
	slugKey          = "slug"
)

// Params an installation's connection keeps, besides
// credentials.AccountParam (the organization's or account's login).
const (
	InstallationParam = "installationId"
	AccountTypeParam  = "accountType"
)

// tokenField is the form field of a member's personal access token.
const tokenField = "token"

// jwtLifetime is how long an app JWT lasts; GitHub allows at most ten
// minutes. It is backdated a minute for clock drift, as GitHub advises.
const jwtLifetime = 9 * time.Minute

// maxResponseBytes bounds a response read.
const maxResponseBytes = 1 << 20

// ErrMemberInstall is returned when a member starts an app install: a
// member connects GitHub with a token.
var ErrMemberInstall = errors.New("github: a member connects with a token, not an app install")

// Config is where GitHub is and what time it is.
type Config struct {
	// WebHost serves apps' install pages: github.com (the default), or a
	// fake.
	WebHost string
	// APIHost serves the REST API: api.github.com (the default), or a fake.
	APIHost string
	// Now defaults to time.Now.
	Now func() time.Time
}

// AppSecret is what a GitHub App's client secret holds.
type AppSecret struct {
	PrivateKey    string // PEM, signs the app's JWTs
	WebhookSecret string // signs the app's webhooks
	Slug          string // names the app's install page
}

// EncodeSecret builds the client secret blob of a GitHub App.
func EncodeSecret(s AppSecret) (credentials.ClientSecret, error) {
	b, err := cbor.Marshal(map[string]string{
		privateKeyKey: s.PrivateKey, webhookSecretKey: s.WebhookSecret, slugKey: s.Slug,
	})
	if err != nil {
		return nil, fmt.Errorf("github: encode app secret: %w", err)
	}
	return b, nil
}

// New returns the github.com provider.
func New(cfg Config) credentials.Provider {
	if cfg.WebHost == "" {
		cfg.WebHost = DefaultWebHost
	}
	if cfg.APIHost == "" {
		cfg.APIHost = DefaultAPIHost
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	i := installer{web: cfg.WebHost, api: cfg.APIHost, now: cfg.Now}
	hosts := []credentials.HostRule{credentials.HostRule(cfg.APIHost), mcpHost}
	return credentials.Provider{
		ID:   ID,
		Name: "GitHub",
		App:  App,
		Hosts: func(credentials.Params) ([]credentials.HostRule, error) {
			return append([]credentials.HostRule{}, hosts...), nil
		},
		MCPURL:     MCPURL,
		Authorizer: bearer{},
		Redirect:   i,
		Form:       tokenForm{},
		Refresher:  i,
		Verifier: verifier{helpers.HMACWebhook{
			Header: "X-Hub-Signature-256", Prefix: "sha256=", SecretField: webhookSecretKey,
		}},
		WebhookAccount: func(p credentials.Params) credentials.SourceAccountID {
			return credentials.SourceAccountID(p[InstallationParam])
		},
	}
}

// verifier checks a delivery's signature, then that it is about the
// connection's own installation: Habitat's App signs every installation's
// deliveries with one secret.
type verifier struct{ sig helpers.HMACWebhook }

func (v verifier) VerifyWebhook(src credentials.Source, body []byte, headers http.Header) error {
	if err := v.sig.VerifyWebhook(src, body, headers); err != nil {
		return err
	}
	var delivery struct {
		Installation struct {
			ID json.Number `json:"id"`
		} `json:"installation"`
	}
	if err := json.Unmarshal(body, &delivery); err != nil {
		return credentials.ErrInvalidSignature
	}
	want := src.Params[InstallationParam]
	if want == "" || delivery.Installation.ID.String() != want {
		return credentials.ErrInvalidSignature
	}
	return nil
}

// bearer sends the connection's token as a bearer token.
type bearer struct{}

func (bearer) Authorize(req *http.Request, src credentials.Source) error {
	if len(src.Credential.Data) == 0 {
		return errors.New("github: credential holds no token")
	}
	req.Header.Set("Authorization", "Bearer "+string(src.Credential.Data))
	return nil
}

// tokenForm takes a member's personal access token.
type tokenForm struct{}

// Fields is one secret field, the token.
func (tokenForm) Fields() []credentials.Field {
	return []credentials.Field{{Name: tokenField, Label: "Personal access token", Secret: true}}
}

// Submit stores the token.
func (tokenForm) Submit(
	_ context.Context,
	values map[string]string,
	_ credentials.Client,
) (credentials.Credential, credentials.Params, error) {
	token := values[tokenField]
	if token == "" {
		return credentials.Credential{}, nil, errors.New("github: token is required")
	}
	return credentials.Credential{Data: []byte(token)}, nil, nil
}

// installer installs the app for an org connection and mints its tokens.
type installer struct {
	web, api string
	now      func() time.Time
}

// Begin sends the browser to the app's install page, which returns to the
// app's Setup URL with state.
func (i installer) Begin(_ context.Context, in credentials.BeginInput) (string, []byte, error) {
	if in.Member != "" {
		return "", nil, ErrMemberInstall
	}
	secrets, err := secretsOf(in.Client)
	if err != nil {
		return "", nil, err
	}
	slug := secrets[slugKey]
	if slug == "" {
		return "", nil, errors.New("github: the app's client names no slug")
	}
	u := url.URL{
		Scheme:   "https",
		Host:     i.web,
		Path:     "/apps/" + url.PathEscape(slug) + "/installations/new",
		RawQuery: url.Values{"state": {in.State}}.Encode(),
	}
	return u.String(), nil, nil
}

// Complete reads the installation GitHub names and mints its first token,
// which also proves the installation is this app's.
func (i installer) Complete(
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
	if err := i.appCall(ctx, in.HTTPClient, in.Client, http.MethodGet,
		"/app/installations/"+id, &inst); err != nil {
		return credentials.Credential{}, nil, err
	}
	cred, err := i.mint(ctx, in.HTTPClient, in.Client, id)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	return cred, credentials.Params{
		InstallationParam:        id,
		credentials.AccountParam: inst.Account.Login,
		AccountTypeParam:         inst.Account.Type,
	}, nil
}

// Refresh mints a new installation token. An installation that is gone
// needs the admin to install the app again; a member's token never
// expires, so is never refreshed.
func (i installer) Refresh(
	ctx context.Context, hc *http.Client, src credentials.Source,
) (credentials.Credential, error) {
	id := src.Params[InstallationParam]
	if id == "" {
		return credentials.Credential{}, fmt.Errorf(
			"github: a token connection cannot refresh: %w", credentials.ErrReauthRequired)
	}
	return i.mint(ctx, hc, src.Client, id)
}

func (i installer) mint(
	ctx context.Context, hc *http.Client, client credentials.Client, id string,
) (credentials.Credential, error) {
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := i.appCall(ctx, hc, client, http.MethodPost,
		"/app/installations/"+id+"/access_tokens", &out); err != nil {
		return credentials.Credential{}, err
	}
	if out.Token == "" {
		return credentials.Credential{}, errors.New("github: no token in the answer")
	}
	return credentials.Credential{Data: []byte(out.Token), ExpiresAt: out.ExpiresAt}, nil
}

// appCall calls the API as the app itself, with a JWT signed by its key.
// 404 means the installation is gone (ErrReauthRequired).
func (i installer) appCall(
	ctx context.Context,
	hc *http.Client,
	client credentials.Client,
	method, path string,
	out any,
) error {
	signed, err := i.appJWT(client)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+i.api+path, nil)
	if err != nil {
		return fmt.Errorf("github: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+signed)
	req.Header.Set("Accept", "application/vnd.github+json")
	if hc == nil {
		hc = http.DefaultClient
	}
	res, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("github: %s %s: %w", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes))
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
func (i installer) appJWT(client credentials.Client) (string, error) {
	secrets, err := secretsOf(client)
	if err != nil {
		return "", err
	}
	key, err := privateKey(secrets[privateKeyKey])
	if err != nil {
		return "", err
	}
	now := i.now()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer:    client.ID,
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
		return nil, errors.New("github: the app's client holds no private key")
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(pemKey))
	if err != nil {
		return nil, fmt.Errorf("github: read private key: %w", err)
	}
	return key, nil
}

func secretsOf(client credentials.Client) (map[string]string, error) {
	m := map[string]string{}
	if len(client.Secret) == 0 {
		return m, nil
	}
	if err := cbor.Unmarshal(client.Secret, &m); err != nil {
		return nil, fmt.Errorf("github: read app secret: %w", err)
	}
	return m, nil
}

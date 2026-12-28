// Package github is the credentials provider for GitHub. It connects two
// ways, by owner:
//
//   - An org installs a GitHub App, Habitat's or its own (the "github" app),
//     in its GitHub organization or account. Connecting sends the browser to
//     the app's install page; GitHub signs the person in to the app and
//     returns them to pear's credential callback with the installation's ID
//     and a code. Anyone can put any ID in that URL, so pear exchanges the
//     code for the person's own token, checks with it that they own the
//     account the installation is on, and revokes it. Pear then mints an
//     installation access token with a JWT signed by the app's key. The
//     token expires within the hour and is minted again on refresh. Webhooks
//     are verified with the app's webhook secret (X-Hub-Signature-256).
//     Connectors use these connections.
//   - A member pastes a personal access token: GitHub's MCP server needs an
//     OAuth or GitHub App per host app, so the MCP door takes tokens.
//
// Either way the connection holds a token, sent as a bearer token to
// GitHub's API and its MCP server.
//
// The app's client ID is the GitHub App's client ID, and its secret is a
// CBOR map holding the app's private key, webhook secret, slug and client
// secret (see [AppSecret]). The App needs these settings at GitHub:
//
//   - Callback URL: pear's credential callback, first if there are several.
//   - "Request user authorization (OAuth) during installation" on. GitHub
//     then takes no Setup URL. Without it no code comes back, and pear
//     refuses the install.
//   - Organization permission "Members", read: it lets the person's token read
//     their own role in the organization. An organization that hasn't accepted
//     it can't be connected.
//
// See https://docs.github.com/en/apps/creating-github-apps, "About the setup
// URL" and "Generating a user access token when a user installs your app"
// (checked 2026-12-28).
package github

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"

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

// Keys of the app's secrets in credentials.Client.Secrets.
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

// jwtLifetime is how long an app JWT lasts; GitHub allows at most ten
// minutes. It is backdated a minute for clock drift, as GitHub advises.
const jwtLifetime = 9 * time.Minute

// revokeTimeout bounds the wait for a person's token to be revoked.
const revokeTimeout = 5 * time.Second

// maxResponseBytes bounds a response read.
const maxResponseBytes = 1 << 20

// ErrMemberInstall is returned when a member starts an app install: a
// member connects GitHub with a token.
var ErrMemberInstall = errors.New("github: a member connects with a token, not an app install")

// ErrNoClientSecret is returned when the app's client has no client secret:
// whoever installs the app could not be checked.
var ErrNoClientSecret = errors.New("github: the app's client has no client secret")

// ErrNotOwner is returned when who installed the app doesn't own the account
// the installation is on.
var ErrNotOwner = errors.New(
	"github: only an owner of the organization or account may connect it")

// Config is where GitHub is and what time it is.
type Config struct {
	// WebHost serves apps' install pages and sign-in: github.com (the default), or a
	// fake.
	WebHost string
	// APIHost serves the REST API: api.github.com (the default), or a fake.
	APIHost string
	// Now defaults to time.Now.
	Now func() time.Time
}

// AppSecret is the secrets of a GitHub App's client.
type AppSecret struct {
	PrivateKey    string // PEM, signs the app's JWTs
	WebhookSecret string // signs the app's webhooks
	Slug          string // names the app's install page
	// ClientSecret exchanges the code of who installed the app, to check
	// that the account is theirs. Without it no install is taken.
	ClientSecret string
}

// Secrets is s as credentials.Client.Secrets holds it.
func (s AppSecret) Secrets() map[string]string {
	return map[string]string{
		privateKeyKey: s.PrivateKey, webhookSecretKey: s.WebhookSecret, slugKey: s.Slug,
		helpers.ClientSecretKey: s.ClientSecret,
	}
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
	// A member's personal access token, or the app's installation token.
	token := helpers.APIKey{Header: "Authorization", Format: "Bearer %s"}
	return credentials.Provider{
		ID:   ID,
		Name: "GitHub",
		App:  App,
		Hosts: func(credentials.Params) ([]credentials.HostRule, error) {
			return append([]credentials.HostRule{}, hosts...), nil
		},
		MCPURL:     MCPURL,
		Authorizer: token,
		Redirect:   i,
		Form:       token,
		Refresher:  i,
		Verifier: helpers.HMACWebhook{
			Header: "X-Hub-Signature-256", Prefix: "sha256=", SecretField: webhookSecretKey,
		},
		WebhookAccount: func(p credentials.Params) credentials.SourceAccountID {
			return credentials.SourceAccountID(p[InstallationParam])
		},
		WebhookEventAccount: func(body []byte) credentials.SourceAccountID {
			var delivery struct {
				Installation struct {
					ID json.Number `json:"id"`
				} `json:"installation"`
			}
			if err := json.Unmarshal(body, &delivery); err != nil {
				return ""
			}
			return credentials.SourceAccountID(delivery.Installation.ID.String())
		},
	}
}

// installer installs the app for an org connection and mints its tokens.
type installer struct {
	web, api string
	now      func() time.Time
}

// Begin sends the browser to the app's install page, which returns to the
// app's callback URL with state.
func (i installer) Begin(_ context.Context, in credentials.BeginInput) (string, []byte, error) {
	if in.Member != "" {
		return "", nil, ErrMemberInstall
	}
	slug := in.Client.Secrets[slugKey]
	if slug == "" {
		return "", nil, errors.New("github: the app's client names no slug")
	}
	if in.Client.Secrets[helpers.ClientSecretKey] == "" {
		return "", nil, ErrNoClientSecret
	}
	u := url.URL{
		Scheme:   "https",
		Host:     i.web,
		Path:     "/apps/" + url.PathEscape(slug) + "/installations/new",
		RawQuery: url.Values{"state": {in.State}}.Encode(),
	}
	return u.String(), nil, nil
}

// account is what an installation is on, or who a person is.
type account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Type  string `json:"type"`
}

// The kinds of account a person can be checked to own. An enterprise's
// installation has neither.
const (
	typeOrganization = "Organization"
	typeUser         = "User"
)

// Complete mints the first token of the installation GitHub names, once the
// person who came back from GitHub proves to own the account it is on.
func (i installer) Complete(
	ctx context.Context, in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	if in.Client.Secrets[helpers.ClientSecretKey] == "" {
		return credentials.Credential{}, nil, ErrNoClientSecret
	}
	// "request" is an install that an owner has yet to agree to.
	if action := in.Callback.Get("setup_action"); in.Callback.Get("error") == "" &&
		action != "install" && action != "update" {
		return credentials.Credential{}, nil,
			fmt.Errorf("github: installation not finished (setup_action %q)", action)
	}
	person, err := i.signIn(ctx, in)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	defer i.revoke(ctx, in, person)
	id := in.Callback.Get("installation_id")
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return credentials.Credential{}, nil, fmt.Errorf("github: bad installation_id %q", id)
	}
	var inst struct {
		Account account `json:"account"`
	}
	if err := i.appCall(ctx, in.HTTPClient, in.Client, http.MethodGet,
		"/app/installations/"+id, &inst); err != nil {
		return credentials.Credential{}, nil, err
	}
	if err := i.checkOwner(ctx, in.HTTPClient, person, inst.Account); err != nil {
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

// signIn exchanges the callback's code for the token of the person who
// installed the app.
func (i installer) signIn(ctx context.Context, in credentials.CompleteInput) (string, error) {
	flow := helpers.OAuth2{
		TokenURL:  "https://" + i.web + "/login/oauth/access_token",
		AuthStyle: oauth2.AuthStyleInParams,
	}
	// GitHub started the sign-in itself, with no redirect URI.
	in.RedirectURI = ""
	cred, _, err := flow.Complete(ctx, in)
	if err != nil {
		return "", fmt.Errorf("github: sign in who installed the app: %w", err)
	}
	token, _, _, err := flow.AccessToken(ctx, credentials.Source{Credential: cred})
	return token, err
}

// checkOwner returns ErrNotOwner unless person, a user token, is of acct
// itself or of an owner of the organization that acct is. That GitHub lists
// the installation to them (GET /user/installations) would not do: it does so
// for anyone who can read one of its repositories. IDs are compared, as a
// login can pass to someone else.
func (i installer) checkOwner(
	ctx context.Context, hc *http.Client, person string, acct account,
) error {
	if acct.ID == 0 {
		return ErrNotOwner
	}
	switch acct.Type {
	case typeUser:
		var user account
		if err := i.personCall(ctx, hc, person, "/user", &user); err != nil {
			return err
		}
		if user.ID != acct.ID {
			return ErrNotOwner
		}
	case typeOrganization:
		var membership struct {
			State        string  `json:"state"`
			Role         string  `json:"role"`
			Organization account `json:"organization"`
		}
		if err := i.personCall(ctx, hc, person,
			"/user/memberships/orgs/"+url.PathEscape(acct.Login), &membership); err != nil {
			return err
		}
		if membership.State != "active" || membership.Role != "admin" ||
			membership.Organization.ID != acct.ID {
			return ErrNotOwner
		}
	default:
		return ErrNotOwner
	}
	return nil
}

// personCall reads path with a person's token. 404, how GitHub answers who
// is not in an organization, is ErrNotOwner.
func (i installer) personCall(
	ctx context.Context, hc *http.Client, person, path string, out any,
) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+i.api+path, http.NoBody)
	if err != nil {
		return fmt.Errorf("github: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+person)
	status, err := do(hc, req, out)
	if status == http.StatusNotFound {
		return ErrNotOwner
	}
	return err
}

// revoke ends a person's token, which pear needs no more. One that can't be
// revoked is dropped, and expires by itself.
func (i installer) revoke(ctx context.Context, in credentials.CompleteInput, person string) {
	// Also when the person has closed the page.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	body, err := json.Marshal(map[string]string{"access_token": person})
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete,
		"https://"+i.api+"/applications/"+url.PathEscape(in.Client.ID)+"/token",
		bytes.NewReader(body))
	if err != nil {
		return
	}
	req.SetBasicAuth(in.Client.ID, in.Client.Secrets[helpers.ClientSecretKey])
	if _, err := do(in.HTTPClient, req, nil); err != nil {
		slog.WarnContext(ctx, "github: revoke the token of who installed the app", "error", err)
	}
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
	req, err := http.NewRequestWithContext(ctx, method, "https://"+i.api+path, http.NoBody)
	if err != nil {
		return fmt.Errorf("github: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+signed)
	status, err := do(hc, req, out)
	if status == http.StatusNotFound {
		return fmt.Errorf("github: installation gone: %w", credentials.ErrReauthRequired)
	}
	return err
}

// do sends req and decodes the answer into out, unless out is nil. It
// returns the answer's status, 0 for none, and an error for one from 300 on.
func do(hc *http.Client, req *http.Request, out any) (int, error) {
	if hc == nil {
		hc = http.DefaultClient
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	path := req.URL.Path
	res, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("github: %s %s: %w", req.Method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes))
	if err != nil {
		return res.StatusCode, fmt.Errorf("github: read %s: %w", path, err)
	}
	if res.StatusCode >= 300 {
		return res.StatusCode, fmt.Errorf(
			"github: %s %s: HTTP %d", req.Method, path, res.StatusCode)
	}
	if out == nil {
		return res.StatusCode, nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return res.StatusCode, fmt.Errorf("github: decode %s: %w", path, err)
	}
	return res.StatusCode, nil
}

// appJWT is the app's JWT: issued by its client ID, signed RS256 by its key.
func (i installer) appJWT(client credentials.Client) (string, error) {
	key, err := privateKey(client.Secrets[privateKeyKey])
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

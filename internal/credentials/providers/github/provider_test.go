package github_test

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/github"
)

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

type testApp struct {
	key    *rsa.PrivateKey
	client credentials.Client
}

func newApp(t *testing.T) testApp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pemKey := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	secret, err := github.EncodeSecret(github.AppSecret{
		PrivateKey: string(pemKey), WebhookSecret: "whsec", Slug: "acme-habitat",
	})
	require.NoError(t, err)
	return testApp{key: key, client: credentials.Client{ID: "Iv1.abc", Secret: secret}}
}

func newProvider(api string) credentials.Provider {
	return github.New(github.Config{APIHost: api, Now: func() time.Time { return now }})
}

// apiServer is GitHub's API for installation 42: it checks the app's JWT and
// mints tokens, or answers 404 once uninstalled.
func apiServer(t *testing.T, app testApp, installed *bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		require.True(t, ok)
		claims := jwt.RegisteredClaims{}
		_, err := jwt.ParseWithClaims(bearer, &claims, func(*jwt.Token) (any, error) {
			return &app.key.PublicKey, nil
		}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithTimeFunc(func() time.Time { return now }))
		require.NoError(t, err)
		require.Equal(t, "Iv1.abc", claims.Issuer)
		if !*installed {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations/42":
			_, _ = w.Write([]byte(`{"id":42,"account":{"login":"acme","type":"Organization"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
			_, _ = w.Write([]byte(`{"token":"ghs_1","expires_at":"2026-12-17T13:00:00Z"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestGitHubProviderFields(t *testing.T) {
	p := github.New(github.Config{})
	require.Equal(t, credentials.ProviderID("github.com"), p.ID)
	require.Equal(t, "GitHub", p.Name)
	require.Equal(t, github.App, p.App)
	require.Equal(t, "https://api.githubcopilot.com/mcp/", p.MCPURL)
	require.Equal(
		t,
		[]credentials.Field{{Name: "token", Label: "Personal access token", Secret: true}},
		p.Form.Fields(),
	)
	hosts, err := p.Hosts(nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"api.github.com", "api.githubcopilot.com"}, hosts)
	_, err = credentials.NewRegistry(p)
	require.NoError(t, err)
}

func TestGitHubProviderMemberTokenIsABearerToken(t *testing.T) {
	p := github.New(github.Config{})
	_, _, err := p.Form.Submit(t.Context(), map[string]string{}, credentials.Client{})
	require.Error(t, err)
	cred, params, err := p.Form.Submit(
		t.Context(), map[string]string{"token": "ghp_1"}, credentials.Client{},
	)
	require.NoError(t, err)
	require.Empty(t, params)

	r, err := http.NewRequest(http.MethodGet, "https://api.github.com/user", http.NoBody)
	require.NoError(t, err)
	require.NoError(t, p.Authorizer.Authorize(r, credentials.Source{Credential: cred}))
	require.Equal(t, "Bearer ghp_1", r.Header.Get("Authorization"))

	// A pasted token has no installation to mint a new one from.
	_, err = p.Refresher.Refresh(t.Context(), nil, credentials.Source{Credential: cred})
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
}

func TestGitHubProviderBeginSendsAnOrgToTheAppsInstallPage(t *testing.T) {
	p := newProvider("api.github.com")
	authURL, _, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
		State: "st", RedirectURI: "https://pear.example/cb", Client: newApp(t).client,
	})
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "github.com", u.Host)
	require.Equal(t, "/apps/acme-habitat/installations/new", u.Path)
	require.Equal(t, "st", u.Query().Get("state"))
}

func TestGitHubProviderBeginRefusesAMemberOrAnAppWithNoSlug(t *testing.T) {
	p := newProvider("api.github.com")
	_, _, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
		State: "st", Member: "did:plc:alice", Client: newApp(t).client,
	})
	require.ErrorIs(t, err, github.ErrMemberInstall)
	_, _, err = p.Redirect.Begin(t.Context(), credentials.BeginInput{
		State: "st", Client: credentials.Client{ID: "Iv1.abc"},
	})
	require.Error(t, err)
}

func TestGitHubProviderCompleteMintsAnInstallationToken(t *testing.T) {
	app := newApp(t)
	installed := true
	srv := apiServer(t, app, &installed)
	p := newProvider(srv.Listener.Addr().String())
	cred, params, err := p.Redirect.Complete(t.Context(), credentials.CompleteInput{
		Callback:   url.Values{"installation_id": {"42"}, "setup_action": {"install"}},
		Client:     app.client,
		HTTPClient: srv.Client(),
	})
	require.NoError(t, err)
	require.Equal(t, time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC), cred.ExpiresAt)
	require.Equal(t, credentials.Params{
		github.InstallationParam: "42", credentials.AccountParam: "acme",
		github.AccountTypeParam: "Organization",
	}, params)

	req := httptest.NewRequest(http.MethodGet, "https://api.github.com/orgs/acme", nil)
	require.NoError(t, p.Authorizer.Authorize(req, credentials.Source{Credential: cred}))
	require.Equal(t, "Bearer ghs_1", req.Header.Get("Authorization"))
}

func TestGitHubProviderCompleteRefusesAPendingOrMissingInstall(t *testing.T) {
	app := newApp(t)
	installed := true
	srv := apiServer(t, app, &installed)
	p := newProvider(srv.Listener.Addr().String())
	for _, cb := range []url.Values{
		{"setup_action": {"install"}},
		{"installation_id": {"42"}, "setup_action": {"request"}},
		{"installation_id": {"../x"}, "setup_action": {"install"}},
	} {
		_, _, err := p.Redirect.Complete(t.Context(), credentials.CompleteInput{
			Callback: cb, Client: app.client, HTTPClient: srv.Client(),
		})
		require.Error(t, err, "callback %v", cb)
	}
}

func TestGitHubProviderRefreshMintsAgainUntilUninstalled(t *testing.T) {
	app := newApp(t)
	installed := true
	srv := apiServer(t, app, &installed)
	p := newProvider(srv.Listener.Addr().String())
	src := credentials.Source{
		Params: credentials.Params{github.InstallationParam: "42"}, Client: app.client,
	}
	cred, err := p.Refresher.Refresh(t.Context(), srv.Client(), src)
	require.NoError(t, err)
	require.Equal(t, "ghs_1", string(cred.Data))

	installed = false
	_, err = p.Refresher.Refresh(t.Context(), srv.Client(), src)
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
}

func TestGitHubProviderVerifiesTheWebhookSignature(t *testing.T) {
	app := newApp(t)
	p := newProvider("api.github.com")
	body := []byte(`{"action":"opened","installation":{"id":42}}`)
	mac := hmac.New(sha256.New, []byte("whsec"))
	mac.Write(body)
	src := credentials.Source{Client: app.client, Params: credentials.Params{github.InstallationParam: "42"}}

	good := http.Header{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(mac.Sum(nil))}}
	require.NoError(t, p.Verifier.VerifyWebhook(src, body, good))
	bad := http.Header{"X-Hub-Signature-256": {"sha256=00"}}
	require.ErrorIs(t, p.Verifier.VerifyWebhook(src, body, bad), credentials.ErrInvalidSignature)
}

// Every org that installs Habitat's GitHub App shares its webhook secret, so
// a signature alone doesn't say whose delivery it is: the delivery must be
// about the connection's own installation.
func TestGitHubProviderRefusesAnotherInstallationsWebhook(t *testing.T) {
	app := newApp(t)
	p := newProvider("api.github.com")
	verify := func(params credentials.Params, body string) error {
		mac := hmac.New(sha256.New, []byte("whsec"))
		mac.Write([]byte(body))
		return p.Verifier.VerifyWebhook(credentials.Source{Client: app.client, Params: params},
			[]byte(body), http.Header{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(mac.Sum(nil))}})
	}
	ours := credentials.Params{github.InstallationParam: "42"}
	require.NoError(t, verify(ours, `{"installation":{"id":42}}`))
	for name, c := range map[string]struct {
		params credentials.Params
		body   string
	}{
		"another installation":        {ours, `{"installation":{"id":43}}`},
		"no installation in delivery": {ours, `{"zen":"hi"}`},
		"no installation on the conn": {nil, `{"installation":{"id":42}}`},
	} {
		require.ErrorIs(t, verify(c.params, c.body), credentials.ErrInvalidSignature, name)
	}
}

func TestGitHubProviderWebhookAccountIsTheInstallation(t *testing.T) {
	p := newProvider("api.github.com")
	require.Equal(t, credentials.SourceAccountID("42"), p.WebhookAccount(credentials.Params{github.InstallationParam: "42"}))
	require.Empty(t, p.WebhookAccount(nil))
}

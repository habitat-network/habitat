package github

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

type testApp struct {
	key    *rsa.PrivateKey
	config credentials.IntegrationConfig
}

func newApp(t *testing.T) testApp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pemKey := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	secret, err := cbor.Marshal(map[string]string{
		PrivateKeyField: string(pemKey), WebhookSecretField: "whsec", SlugField: "acme-habitat",
	})
	require.NoError(t, err)
	return testApp{key: key, config: credentials.IntegrationConfig{ClientID: "Iv1.abc", Secret: secret}}
}

func newProvider(api string) credentials.Provider {
	return New(Config{WebHost: "github.com", APIHost: api, Now: func() time.Time { return now }})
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

func TestGitHubProviderHostsIsTheAPI(t *testing.T) {
	hosts, err := newProvider("api.github.com").Hosts(nil, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"api.github.com"}, hosts)
}

func TestGitHubProviderBeginSendsToTheAppsInstallPage(t *testing.T) {
	p := newProvider("api.github.com").(credentials.RedirectConnector)
	authURL, _, err := p.Begin(context.Background(), credentials.BeginInput{
		State: "st", RedirectURI: "https://pear.example/cb", Integration: newApp(t).config,
	})
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "github.com", u.Host)
	require.Equal(t, "/apps/acme-habitat/installations/new", u.Path)
	require.Equal(t, "st", u.Query().Get("state"))
}

func TestGitHubProviderBeginNeedsTheSlug(t *testing.T) {
	p := newProvider("api.github.com").(credentials.RedirectConnector)
	_, _, err := p.Begin(context.Background(), credentials.BeginInput{
		State: "st", Integration: credentials.IntegrationConfig{ClientID: "Iv1.abc"},
	})
	require.Error(t, err)
}

func TestGitHubProviderCompleteMintsAnInstallationToken(t *testing.T) {
	app := newApp(t)
	installed := true
	srv := apiServer(t, app, &installed)
	p := newProvider(srv.Listener.Addr().String())
	cred, params, err := p.(credentials.RedirectConnector).Complete(context.Background(), credentials.CompleteInput{
		Callback:    url.Values{"installation_id": {"42"}, "setup_action": {"install"}},
		Integration: app.config,
		Client:      srv.Client(),
	})
	require.NoError(t, err)
	require.Equal(t, time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC), cred.ExpiresAt)
	require.Equal(t, credentials.Params{
		InstallationParam: "42", AccountParam: "acme", AccountTypeParam: "Organization",
	}, params)

	req := httptest.NewRequest(http.MethodGet, "https://api.github.com/orgs/acme", nil)
	require.NoError(t, p.Authorize(req, credentials.Source{Credential: cred}))
	require.Equal(t, "Bearer ghs_1", req.Header.Get("Authorization"))
}

func TestGitHubProviderCompleteRefusesAPendingOrMissingInstall(t *testing.T) {
	app := newApp(t)
	installed := true
	srv := apiServer(t, app, &installed)
	p := newProvider(srv.Listener.Addr().String()).(credentials.RedirectConnector)
	for _, cb := range []url.Values{
		{"setup_action": {"install"}},
		{"installation_id": {"42"}, "setup_action": {"request"}},
		{"installation_id": {"../x"}, "setup_action": {"install"}},
	} {
		_, _, err := p.Complete(context.Background(), credentials.CompleteInput{
			Callback: cb, Integration: app.config, Client: srv.Client(),
		})
		require.Error(t, err, "callback %v", cb)
	}
}

func TestGitHubProviderRefreshMintsAgainUntilUninstalled(t *testing.T) {
	app := newApp(t)
	installed := true
	srv := apiServer(t, app, &installed)
	p := newProvider(srv.Listener.Addr().String()).(credentials.Refresher)
	src := credentials.Source{
		Params: credentials.Params{InstallationParam: "42"}, Integration: app.config,
	}
	cred, err := p.Refresh(context.Background(), srv.Client(), src)
	require.NoError(t, err)
	var data struct{ Token string }
	require.NoError(t, json.Unmarshal(cred.Data, &data))
	require.Equal(t, "ghs_1", data.Token)

	installed = false
	_, err = p.Refresh(context.Background(), srv.Client(), src)
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
}

func TestGitHubProviderVerifiesTheWebhookSignature(t *testing.T) {
	app := newApp(t)
	p := newProvider("api.github.com").(credentials.WebhookVerifier)
	body := []byte(`{"action":"opened"}`)
	mac := hmac.New(sha256.New, []byte("whsec"))
	mac.Write(body)
	src := credentials.Source{Integration: app.config}

	good := http.Header{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(mac.Sum(nil))}}
	require.NoError(t, p.VerifyWebhook(src, body, good))
	bad := http.Header{"X-Hub-Signature-256": {"sha256=00"}}
	require.ErrorIs(t, p.VerifyWebhook(src, body, bad), credentials.ErrInvalidSignature)
}

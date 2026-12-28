package github_test

import (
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

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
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
	secret := github.AppSecret{
		PrivateKey: string(pemKey), WebhookSecret: "whsec", Slug: "acme-habitat",
		ClientSecret: "app-secret",
	}
	return testApp{key: key, client: credentials.Client{ID: "Iv1.abc", Secrets: secret.Secrets()}}
}

func newProvider(host string) credentials.Provider {
	return github.New(github.Config{
		WebHost: host, APIHost: host, Now: func() time.Time { return now },
	})
}

// fakeGitHub is GitHub for installation 42 of the app. It checks the app's
// JWT and its client's secret, and knows one person, who signs in with the
// code "good". The zero value of what a test doesn't set is an answer 404.
type fakeGitHub struct {
	*httptest.Server
	app testApp

	account    string // the installation's account; "" once uninstalled
	user       string // GET /user
	membership string // GET /user/memberships/orgs/acme
	failing    string // a path that answers 500

	minted  int      // installation tokens
	revoked []string // user tokens
}

const (
	orgAccount  = `{"id":7,"login":"acme","type":"Organization"}`
	ownerOfAcme = `{"state":"active","role":"admin","organization":{"id":7,"login":"acme"}}`
)

func newGitHub(t *testing.T, app testApp) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{
		app: app, account: orgAccount, membership: ownerOfAcme, user: `{"id":1,"login":"ann"}`,
	}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == g.failing {
			http.Error(w, "{}", http.StatusInternalServerError)
			return
		}
		answer := func(body string) {
			if body == "" {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /login/oauth/access_token":
			// GitHub answers refusals with HTTP 200 too.
			switch {
			case r.PostFormValue("client_id") != "Iv1.abc",
				r.PostFormValue("client_secret") != "app-secret":
				answer(`{"error":"incorrect_client_credentials"}`)
			case r.PostFormValue("code") != "good":
				answer(`{"error":"bad_verification_code"}`)
			default:
				answer(`{"access_token":"ghu_1","token_type":"bearer","expires_in":28800}`)
			}
		case "DELETE /applications/Iv1.abc/token":
			id, secret, _ := r.BasicAuth()
			assert.Equal(t, "Iv1.abc app-secret", id+" "+secret)
			var body struct {
				AccessToken string `json:"access_token"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			g.revoked = append(g.revoked, body.AccessToken)
			w.WriteHeader(http.StatusNoContent)
		case "GET /user":
			assert.Equal(t, "Bearer ghu_1", r.Header.Get("Authorization"))
			answer(g.user)
		case "GET /user/memberships/orgs/acme":
			assert.Equal(t, "Bearer ghu_1", r.Header.Get("Authorization"))
			answer(g.membership)
		case "GET /app/installations/42":
			g.checkJWT(t, r)
			if g.account == "" {
				answer("")
				return
			}
			answer(`{"id":42,"account":` + g.account + `}`)
		case "POST /app/installations/42/access_tokens":
			g.checkJWT(t, r)
			if g.account == "" {
				answer("")
				return
			}
			g.minted++
			answer(`{"token":"ghs_1","expires_at":"2026-12-17T13:00:00Z"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *fakeGitHub) checkJWT(t *testing.T, r *http.Request) {
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	assert.True(t, ok)
	claims := jwt.RegisteredClaims{}
	_, err := jwt.ParseWithClaims(bearer, &claims, func(*jwt.Token) (any, error) {
		return &g.app.key.PublicKey, nil
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithTimeFunc(func() time.Time { return now }))
	assert.NoError(t, err)
	assert.Equal(t, "Iv1.abc", claims.Issuer)
}

// complete finishes a connect with what GitHub sent the browser back with.
func (g *fakeGitHub) complete(
	t *testing.T, callback url.Values,
) (credentials.Credential, credentials.Params, error) {
	t.Helper()
	return newProvider(g.Listener.Addr().String()).Redirect.Complete(
		t.Context(), credentials.CompleteInput{
			Callback: callback, Client: g.app.client, HTTPClient: g.Client(),
		})
}

// installed is the callback of someone who installed the app and signed in.
func installed() url.Values {
	return url.Values{
		"installation_id": {"42"}, "setup_action": {"install"}, "code": {"good"},
	}
}

func TestGitHubProviderFields(t *testing.T) {
	p := github.New(github.Config{})
	require.Equal(t, credentials.ProviderID("github.com"), p.ID)
	require.Equal(t, "GitHub", p.Name)
	require.Equal(t, github.App, p.App)
	require.Equal(t, "https://api.githubcopilot.com/mcp/", p.MCPURL)
	require.Equal(
		t,
		[]credentials.Field{{Name: "apiKey", Label: "API key", Secret: true}},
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
		t.Context(), map[string]string{"apiKey": "ghp_1"}, credentials.Client{},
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
	p := newProvider("github.com")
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
	g := newGitHub(t, newApp(t))
	cred, params, err := g.complete(t, installed())
	require.NoError(t, err)
	require.Equal(t, time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC), cred.ExpiresAt)
	require.Equal(t, credentials.Params{
		github.InstallationParam: "42", credentials.AccountParam: "acme",
		github.AccountTypeParam: "Organization",
	}, params)
	require.Equal(t, "ghs_1", string(cred.Data))
	// The person's own token is not needed again.
	require.Equal(t, []string{"ghu_1"}, g.revoked)

	req := httptest.NewRequest(http.MethodGet, "https://api.github.com/orgs/acme", http.NoBody)
	p := github.New(github.Config{})
	require.NoError(t, p.Authorizer.Authorize(req, credentials.Source{Credential: cred}))
	require.Equal(t, "Bearer ghs_1", req.Header.Get("Authorization"))
}

func TestGitHubProviderCompleteTakesThePersonsOwnAccount(t *testing.T) {
	g := newGitHub(t, newApp(t))
	g.account, g.membership = `{"id":1,"login":"ann","type":"User"}`, ""
	callback := installed()
	callback.Set("setup_action", "update")
	_, params, err := g.complete(t, callback)
	require.NoError(t, err)
	require.Equal(t, "ann", params[credentials.AccountParam])
	require.Equal(t, "User", params[github.AccountTypeParam])
}

// Anyone can name an installation in the callback's URL, so only an owner of
// the account it is on may connect it.
func TestGitHubProviderCompleteRefusesWhoIsNoOwnerOfTheAccount(t *testing.T) {
	for name, set := range map[string]func(g *fakeGitHub){
		// GitHub lists the installation to them in GET /user/installations.
		"an outside collaborator": func(g *fakeGitHub) { g.membership = "" },
		"a member": func(g *fakeGitHub) {
			g.membership = strings.Replace(ownerOfAcme, "admin", "member", 1)
		},
		"a billing manager": func(g *fakeGitHub) {
			g.membership = strings.Replace(ownerOfAcme, "admin", "billing_manager", 1)
		},
		"an owner who hasn't accepted yet": func(g *fakeGitHub) {
			g.membership = strings.Replace(ownerOfAcme, "active", "pending", 1)
		},
		"an owner of another organization that took the name": func(g *fakeGitHub) {
			g.membership = strings.Replace(ownerOfAcme, `"id":7`, `"id":8`, 1)
		},
		"another person's account": func(g *fakeGitHub) {
			g.account = `{"id":2,"login":"bo","type":"User"}`
		},
		"an account of a kind nobody can be checked for": func(g *fakeGitHub) {
			g.account = `{"id":7,"slug":"acme"}`
		},
		"an answer that names nobody": func(g *fakeGitHub) {
			g.account, g.user = `{"login":"acme","type":"User"}`, `{}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitHub(t, newApp(t))
			set(g)
			_, _, err := g.complete(t, installed())
			require.ErrorIs(t, err, github.ErrNotOwner)
			require.Zero(t, g.minted)
			require.Equal(t, []string{"ghu_1"}, g.revoked)
		})
	}
}

func TestGitHubProviderCompleteRefusesWhenItCannotCheck(t *testing.T) {
	for name, path := range map[string]string{
		"who the person is":     "/login/oauth/access_token",
		"the installation":      "/app/installations/42",
		"the person's own role": "/user/memberships/orgs/acme",
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitHub(t, newApp(t))
			g.failing = path
			_, _, err := g.complete(t, installed())
			require.Error(t, err)
			require.Zero(t, g.minted)
		})
	}
	g := newGitHub(t, newApp(t))
	g.account, g.failing = `{"id":1,"login":"ann","type":"User"}`, "/user"
	_, _, err := g.complete(t, installed())
	require.Error(t, err)
	require.Zero(t, g.minted)
}

func TestGitHubProviderCompleteRefusesAnIncompleteCallback(t *testing.T) {
	for name, change := range map[string]func(url.Values){
		"no code":                   func(v url.Values) { v.Del("code") },
		"a code GitHub didn't give": func(v url.Values) { v.Set("code", "guessed") },
		"no sign-in":                func(v url.Values) { v.Set("error", "access_denied") },
		"no installation":           func(v url.Values) { v.Del("installation_id") },
		"no number":                 func(v url.Values) { v.Set("installation_id", "../x") },
		"an owner has yet to agree": func(v url.Values) { v.Set("setup_action", "request") },
		"no action":                 func(v url.Values) { v.Del("setup_action") },
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitHub(t, newApp(t))
			callback := installed()
			change(callback)
			_, _, err := g.complete(t, callback)
			require.Error(t, err)
			require.Zero(t, g.minted)
		})
	}
}

// Without the client secret nobody can be checked, so nothing is installed.
func TestGitHubProviderRefusesAnInstallWithNoClientSecret(t *testing.T) {
	g := newGitHub(t, newApp(t))
	delete(g.app.client.Secrets, helpers.ClientSecretKey)
	_, _, err := newProvider("github.com").Redirect.Begin(
		t.Context(), credentials.BeginInput{State: "st", Client: g.app.client})
	require.ErrorIs(t, err, github.ErrNoClientSecret)
	_, _, err = g.complete(t, installed())
	require.ErrorIs(t, err, github.ErrNoClientSecret)
	require.Zero(t, g.minted)
}

func TestGitHubProviderCompleteOutlivesAFailedRevocation(t *testing.T) {
	g := newGitHub(t, newApp(t))
	g.failing = "/applications/Iv1.abc/token"
	_, _, err := g.complete(t, installed())
	require.NoError(t, err)
}

func TestGitHubProviderRefreshMintsAgainUntilUninstalled(t *testing.T) {
	g := newGitHub(t, newApp(t))
	p := newProvider(g.Listener.Addr().String())
	src := credentials.Source{
		Params: credentials.Params{github.InstallationParam: "42"}, Client: g.app.client,
	}
	cred, err := p.Refresher.Refresh(t.Context(), g.Client(), src)
	require.NoError(t, err)
	require.Equal(t, "ghs_1", string(cred.Data))

	g.account = ""
	_, err = p.Refresher.Refresh(t.Context(), g.Client(), src)
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
}

func TestGitHubProviderVerifiesTheWebhookSignature(t *testing.T) {
	app := newApp(t)
	p := newProvider("api.github.com")
	body := []byte(`{"action":"opened","installation":{"id":42}}`)
	mac := hmac.New(sha256.New, []byte("whsec"))
	mac.Write(body)
	src := credentials.Source{
		Client: app.client,
		Params: credentials.Params{github.InstallationParam: "42"},
	}

	good := http.Header{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(mac.Sum(nil))}}
	require.NoError(t, p.Verifier.VerifyWebhook(src, body, good))
	bad := http.Header{"X-Hub-Signature-256": {"sha256=00"}}
	require.ErrorIs(t, p.Verifier.VerifyWebhook(src, body, bad), credentials.ErrInvalidSignature)
}

// Every org that installs Habitat's GitHub App shares its webhook secret, so
// a signature alone doesn't say whose delivery it is. The provider reads the
// installation a delivery names; the store refuses one that is not the
// connection's own.
func TestGitHubProviderWebhookEventAccountIsTheDeliverysInstallation(t *testing.T) {
	p := newProvider("api.github.com")
	for name, c := range map[string]struct {
		body string
		want credentials.SourceAccountID
	}{
		"an installation": {`{"installation":{"id":42}}`, "42"},
		"no installation": {`{"zen":"hi"}`, ""},
		"not json":        {`installation=42`, ""},
	} {
		require.Equal(t, c.want, p.WebhookEventAccount([]byte(c.body)), name)
	}
}

func TestGitHubProviderWebhookAccountIsTheInstallation(t *testing.T) {
	p := newProvider("api.github.com")
	require.Equal(
		t,
		credentials.SourceAccountID("42"),
		p.WebhookAccount(credentials.Params{github.InstallationParam: "42"}),
	)
	require.Empty(t, p.WebhookAccount(nil))
}

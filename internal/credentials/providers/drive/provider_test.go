package drive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

func integration(t *testing.T) credentials.IntegrationConfig {
	t.Helper()
	secret, err := helpers.EncodeClientSecret("cs")
	require.NoError(t, err)
	return credentials.IntegrationConfig{ClientID: "client1.apps.googleusercontent.com", Secret: secret}
}

func TestDriveProviderGoogleHosts(t *testing.T) {
	hosts, err := New(Config{}).Hosts(nil, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"www.googleapis.com"}, hosts)
}

func TestDriveProviderFakeHost(t *testing.T) {
	hosts, err := New(Config{Host: "fakedrive.test"}).Hosts(nil, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"fakedrive.test"}, hosts)
}

func TestDriveProviderBeginAsksForOfflineReadOnlyAccess(t *testing.T) {
	p := New(Config{}).(credentials.RedirectConnector)
	authURL, _, err := p.Begin(context.Background(), credentials.BeginInput{
		State: "st", RedirectURI: "https://pear.example/cb", Integration: integration(t),
	})
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "accounts.google.com", u.Host)
	require.Equal(t, "/o/oauth2/v2/auth", u.Path)
	q := u.Query()
	require.Equal(t, "client1.apps.googleusercontent.com", q.Get("client_id"))
	require.Equal(t, "st", q.Get("state"))
	require.Equal(t, "offline", q.Get("access_type"))
	require.Equal(t, "consent", q.Get("prompt"))
	require.Equal(t, "openid email "+
		"https://www.googleapis.com/auth/drive.readonly "+
		"https://www.googleapis.com/auth/admin.directory.group.member.readonly "+
		"https://www.googleapis.com/auth/admin.directory.user.readonly",
		q.Get("scope"))
}

// idToken is an unsigned ID token carrying claims: the provider reads it
// straight from Google's token endpoint over TLS, so it does not verify it.
func idToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	b, err := json.Marshal(claims)
	require.NoError(t, err)
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." + enc.EncodeToString(b) + ".sig"
}

func tokenServer(t *testing.T, body map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/token", r.URL.Path)
		require.NoError(t, r.ParseForm())
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDriveProviderCompleteKeepsAccountAndDomain(t *testing.T) {
	srv := tokenServer(t, map[string]any{
		"access_token": "ya29.a", "token_type": "Bearer", "refresh_token": "1//r", "expires_in": 3599,
		"id_token": idToken(t, map[string]any{"email": "Admin@Acme.example", "hd": "acme.example", "sub": "101"}),
	})
	host := srv.Listener.Addr().String()
	p := New(Config{Host: host})
	cred, params, err := p.(credentials.RedirectConnector).Complete(context.Background(), credentials.CompleteInput{
		RedirectURI: "https://pear.example/cb",
		Callback:    url.Values{"code": {"c1"}},
		Integration: integration(t),
		Client:      srv.Client(),
	})
	require.NoError(t, err)
	require.Equal(t, credentials.Params{
		AccountParam: "admin@acme.example", DomainParam: "acme.example", SubjectParam: "101",
	}, params)
	tok, err := helpers.DecodeOAuth2Token(cred)
	require.NoError(t, err)
	require.Equal(t, "1//r", tok.RefreshToken)

	req, err := http.NewRequest(http.MethodGet, "https://"+host+"/drive/v3/files", nil)
	require.NoError(t, err)
	require.NoError(t, p.Authorize(req, credentials.Source{Credential: cred, Params: params}))
	require.Equal(t, "Bearer ya29.a", req.Header.Get("Authorization"))
}

func TestDriveProviderCompleteWithoutIDTokenKeepsNoParams(t *testing.T) {
	srv := tokenServer(t, map[string]any{"access_token": "ya29.a", "token_type": "Bearer"})
	p := New(Config{Host: srv.Listener.Addr().String()})
	_, params, err := p.(credentials.RedirectConnector).Complete(context.Background(), credentials.CompleteInput{
		RedirectURI: "https://pear.example/cb", Callback: url.Values{"code": {"c1"}},
		Integration: integration(t), Client: srv.Client(),
	})
	require.NoError(t, err)
	require.Empty(t, params)
}

func TestDriveProviderRefreshes(t *testing.T) {
	_, ok := New(Config{}).(credentials.Refresher)
	require.True(t, ok)
}

package slack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func integration(t *testing.T, secrets map[string]string) credentials.IntegrationConfig {
	t.Helper()
	b, err := cbor.Marshal(secrets)
	require.NoError(t, err)
	return credentials.IntegrationConfig{ClientID: "C123", Secret: b}
}

func newProvider(host string) credentials.Provider {
	return New(Config{Host: host, Now: func() time.Time { return now }})
}

func TestSlackProviderHosts(t *testing.T) {
	hosts, err := newProvider("slack.com").Hosts(nil, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"slack.com"}, hosts)
}

func TestSlackProviderBeginAsksForBotScopes(t *testing.T) {
	p := newProvider("slack.com").(credentials.RedirectConnector)
	authURL, _, err := p.Begin(context.Background(), credentials.BeginInput{
		State: "st", RedirectURI: "https://pear.example/cb",
		Integration: integration(t, map[string]string{"client_secret": "cs"}),
	})
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "slack.com", u.Host)
	require.Equal(t, "/oauth/v2/authorize", u.Path)
	q := u.Query()
	require.Equal(t, "C123", q.Get("client_id"))
	require.Equal(t, "st", q.Get("state"))
	require.Equal(t,
		"channels:read channels:history groups:read groups:history users:read users:read.email",
		q.Get("scope"))
}

func slackTokenServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/oauth.v2.access", r.URL.Path)
		require.NoError(t, r.ParseForm())
		require.Equal(t, "code1", r.Form.Get("code"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSlackProviderCompleteKeepsBotTokenAndTeam(t *testing.T) {
	srv := slackTokenServer(t, `{"ok":true,"access_token":"xoxb-1","token_type":"bot",
		"scope":"channels:read","bot_user_id":"UBOT","team":{"id":"T1","name":"Acme"}}`)
	host := srv.Listener.Addr().String()
	p := newProvider(host)
	cred, params, err := p.(credentials.RedirectConnector).Complete(context.Background(), credentials.CompleteInput{
		RedirectURI: "https://pear.example/cb",
		Callback:    url.Values{"code": {"code1"}},
		Integration: integration(t, map[string]string{"client_secret": "cs"}),
		Client:      srv.Client(),
	})
	require.NoError(t, err)
	require.Equal(t, credentials.Params{"teamId": "T1", "teamName": "Acme", "botUserId": "UBOT"}, params)

	req, err := http.NewRequest(http.MethodGet, "https://"+host+"/api/conversations.list", nil)
	require.NoError(t, err)
	require.NoError(t, p.Authorize(req, credentials.Source{Credential: cred, Params: params}))
	require.Equal(t, "Bearer xoxb-1", req.Header.Get("Authorization"))
}

func TestSlackProviderCompleteRefusesSlackError(t *testing.T) {
	srv := slackTokenServer(t, `{"ok":false,"error":"invalid_code"}`)
	p := newProvider(srv.Listener.Addr().String())
	_, _, err := p.(credentials.RedirectConnector).Complete(context.Background(), credentials.CompleteInput{
		Callback:    url.Values{"code": {"code1"}},
		Integration: integration(t, map[string]string{"client_secret": "cs"}),
		Client:      srv.Client(),
	})
	require.Error(t, err)
}

func sign(secret, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "v0:%s:%s", ts, body)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func TestSlackProviderVerifyWebhook(t *testing.T) {
	p := newProvider("slack.com").(credentials.WebhookVerifier)
	src := credentials.Source{Integration: integration(t, map[string]string{
		"client_secret": "cs", "signing_secret": "sign",
	})}
	body := []byte(`{"type":"event_callback"}`)
	ts := strconv.FormatInt(now.Unix(), 10)
	headers := func(ts, sig string) http.Header {
		return http.Header{"X-Slack-Request-Timestamp": {ts}, "X-Slack-Signature": {sig}}
	}
	require.NoError(t, p.VerifyWebhook(src, body, headers(ts, sign("sign", ts, body))))

	stale := strconv.FormatInt(now.Add(-6*time.Minute).Unix(), 10)
	for name, h := range map[string]http.Header{
		"no headers":      {},
		"wrong secret":    headers(ts, sign("other", ts, body)),
		"stale timestamp": headers(stale, sign("sign", stale, body)),
		"bad timestamp":   headers("soon", sign("sign", "soon", body)),
		"no version":      headers(ts, sign("sign", ts, body)[3:]),
	} {
		require.ErrorIs(t, p.VerifyWebhook(src, body, h), credentials.ErrInvalidSignature, name)
	}
	require.ErrorIs(t, p.VerifyWebhook(src, []byte("tampered"), headers(ts, sign("sign", ts, body))),
		credentials.ErrInvalidSignature)

	noSecret := credentials.Source{Integration: integration(t, map[string]string{"client_secret": "cs"})}
	require.ErrorIs(t, p.VerifyWebhook(noSecret, body, headers(ts, sign("", ts, body))),
		credentials.ErrInvalidSignature)
}

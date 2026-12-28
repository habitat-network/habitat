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
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func newProvider(host string) credentials.Provider {
	return New(Config{Host: host, Now: func() time.Time { return now }})
}

func client(t *testing.T) credentials.Client {
	t.Helper()
	return credentials.Client{ID: "C123", Secrets: map[string]string{
		"client_secret": "cs", SigningSecretKey: "sign",
	}}
}

// tokenServer answers path with body, checking the code exchange's form.
func tokenServer(t *testing.T, path, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, path, r.URL.Path)
		require.NoError(t, r.ParseForm())
		require.Equal(t, "code1", r.Form.Get("code"))
		require.Equal(t, "C123", r.Form.Get("client_id"))
		require.Equal(t, "cs", r.Form.Get("client_secret"))
		require.Equal(t, "https://pear.example/cb", r.Form.Get("redirect_uri"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// connect runs Begin then Complete against srv, as member (or the org for
// ""), returning the authorize URL and Complete's results.
func connect(
	t *testing.T,
	srv *httptest.Server,
	member string,
) (*url.URL, credentials.Credential, credentials.Params, error) {
	t.Helper()
	p := newProvider(srv.Listener.Addr().String())
	authURL, flow, err := p.Redirect.Begin(context.Background(), credentials.BeginInput{
		State: "st", RedirectURI: "https://pear.example/cb",
		Member: syntax.DID(member), Client: client(t),
	})
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	cred, params, err := p.Redirect.Complete(context.Background(), credentials.CompleteInput{
		Flow:        flow,
		RedirectURI: "https://pear.example/cb",
		Callback:    url.Values{"code": {"code1"}, "state": {"st"}},
		Client:      client(t),
		HTTPClient:  srv.Client(),
	})
	return u, cred, params, err
}

const botResponse = `{"ok":true,"access_token":"xoxb-1","token_type":"bot",
	"scope":"channels:read","bot_user_id":"UBOT","app_id":"A1",
	"team":{"id":"T1","name":"Acme"},"enterprise":null}`

const userResponse = `{"ok":true,"access_token":"xoxp-1","token_type":"Bearer",
	"scope":"search:read.public","user_id":"U1","app_id":"A1",
	"team":{"id":"T1","name":"Acme"},"enterprise":null}`

func TestOrgConnectUsesBotFlow(t *testing.T) {
	srv := tokenServer(t, "/api/oauth.v2.access", botResponse)
	u, cred, params, err := connect(t, srv, "")
	require.NoError(t, err)

	require.Equal(t, srv.Listener.Addr().String(), u.Host)
	require.Equal(t, "/oauth/v2/authorize", u.Path)
	q := u.Query()
	require.Equal(t, "C123", q.Get("client_id"))
	require.Equal(t, "st", q.Get("state"))
	require.Equal(t, "code", q.Get("response_type"))
	require.Equal(t,
		"channels:read,channels:history,groups:read,groups:history,users:read,users:read.email",
		q.Get("scope"))
	require.Empty(t, q.Get("user_scope"))

	require.Equal(t, credentials.Params{
		credentials.AccountParam: "Acme", "teamId": "T1", "botUserId": "UBOT", "tokenKind": "bot",
	}, params)
	require.True(t, cred.ExpiresAt.IsZero(), "bot tokens without rotation do not expire")
}

func TestMemberConnectUsesUserFlow(t *testing.T) {
	srv := tokenServer(t, "/api/oauth.v2.user.access", userResponse)
	u, _, params, err := connect(t, srv, "did:plc:member")
	require.NoError(t, err)

	require.Equal(t, "/oauth/v2_user/authorize", u.Path)
	require.Equal(t, strings.Join(MemberScopes, " "), u.Query().Get("scope"))
	require.Equal(t, "code", u.Query().Get("response_type"))
	require.Contains(t, MemberScopes, "search:read.public")
	require.Contains(t, MemberScopes, "files:write")
	require.Len(t, MemberScopes, 34)

	require.Equal(t, credentials.Params{
		credentials.AccountParam: "Acme", "teamId": "T1", "userId": "U1", "tokenKind": "user",
	}, params)
}

func TestAccountIsTeamName(t *testing.T) {
	for name, tc := range map[string]struct{ path, body, member string }{
		"org":    {"/api/oauth.v2.access", botResponse, ""},
		"member": {"/api/oauth.v2.user.access", userResponse, "did:plc:member"},
	} {
		srv := tokenServer(t, tc.path, tc.body)
		_, _, params, err := connect(t, srv, tc.member)
		require.NoError(t, err, name)
		require.Equal(t, "Acme", params[credentials.AccountParam], name)
	}
}

func TestAuthorizeAlwaysBearer(t *testing.T) {
	srv := tokenServer(t, "/api/oauth.v2.access", botResponse)
	_, cred, params, err := connect(t, srv, "")
	require.NoError(t, err)

	p := newProvider(srv.Listener.Addr().String())
	api := "https://slack.com/api/conversations.list"
	req, err := http.NewRequest(http.MethodGet, api, http.NoBody)
	require.NoError(t, err)
	src := credentials.Source{Credential: cred, Params: params}
	require.NoError(t, p.Authorizer.Authorize(req, src))
	require.Equal(t, "Bearer xoxb-1", req.Header.Get("Authorization"))
}

func TestCompleteRefusesSlackError(t *testing.T) {
	srv := tokenServer(t, "/api/oauth.v2.access", `{"ok":false,"error":"invalid_code"}`)
	_, _, _, err := connect(t, srv, "")
	var oe *credentials.OAuth2Error
	require.ErrorAs(t, err, &oe)
	require.Equal(t, "invalid_code", oe.Code)
}

func TestCompleteRefusesCallbackError(t *testing.T) {
	p := newProvider("slack.com")
	_, _, err := p.Redirect.Complete(context.Background(), credentials.CompleteInput{
		Callback: url.Values{"error": {"access_denied"}},
		Client:   client(t),
	})
	var oe *credentials.OAuth2Error
	require.ErrorAs(t, err, &oe)
	require.Equal(t, "access_denied", oe.Code)
}

func TestRotatedTokenRefreshes(t *testing.T) {
	var refreshes int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("grant_type") == "refresh_token" {
			refreshes++
			require.Equal(t, "/api/oauth.v2.user.access", r.URL.Path)
			require.Equal(t, "xoxe-1", r.Form.Get("refresh_token"))
			require.Equal(t, "cs", r.Form.Get("client_secret"))
			if refreshes > 1 {
				_, _ = w.Write([]byte(`{"ok":false,"error":"invalid_refresh_token"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"access_token":"xoxe.xoxp-2",
				"refresh_token":"xoxe-1","expires_in":43200,"token_type":"Bearer",
				"team":{"id":"T1","name":"Acme"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"access_token":"xoxe.xoxp-1",
			"refresh_token":"xoxe-1","expires_in":43200,"token_type":"Bearer",
			"user_id":"U1","team":{"id":"T1","name":"Acme"}}`))
	}))
	t.Cleanup(srv.Close)

	_, cred, params, err := connect(t, srv, "did:plc:member")
	require.NoError(t, err)
	require.Equal(t, now.Add(12*time.Hour), cred.ExpiresAt)

	p := newProvider(srv.Listener.Addr().String())
	src := credentials.Source{Credential: cred, Params: params, Client: client(t)}
	got, err := p.Refresher.Refresh(context.Background(), srv.Client(), src)
	require.NoError(t, err)
	require.Equal(t, now.Add(12*time.Hour), got.ExpiresAt)
	req, err := http.NewRequest(http.MethodGet, "https://slack.com/api/auth.test", http.NoBody)
	require.NoError(t, err)
	require.NoError(t, p.Authorizer.Authorize(req, credentials.Source{Credential: got}))
	require.Equal(t, "Bearer xoxe.xoxp-2", req.Header.Get("Authorization"))

	_, err = p.Refresher.Refresh(context.Background(), srv.Client(), src)
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
}

func TestRefreshWithoutRotationNeedsReauth(t *testing.T) {
	srv := tokenServer(t, "/api/oauth.v2.access", botResponse)
	_, cred, params, err := connect(t, srv, "")
	require.NoError(t, err)
	p := newProvider("slack.com")
	_, err = p.Refresher.Refresh(context.Background(), nil,
		credentials.Source{Credential: cred, Params: params, Client: client(t)})
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
}

func sign(secret, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "v0:%s:%s", ts, body)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyWebhook(t *testing.T) {
	p := newProvider("slack.com").Verifier
	src := credentials.Source{Client: client(t), Params: credentials.Params{paramTeamID: "T1"}}
	body := []byte(`{"type":"event_callback","team_id":"T1"}`)
	ts := strconv.FormatInt(now.Unix(), 10)
	headers := func(ts, sig string) http.Header {
		return http.Header{"X-Slack-Request-Timestamp": {ts}, "X-Slack-Signature": {sig}}
	}
	require.NoError(t, p.VerifyWebhook(src, body, headers(ts, sign("sign", ts, body))))

	stale := strconv.FormatInt(now.Add(-6*time.Minute).Unix(), 10)
	future := strconv.FormatInt(now.Add(6*time.Minute).Unix(), 10)
	for name, h := range map[string]http.Header{
		"no headers":       {},
		"bad signature":    headers(ts, sign("other", ts, body)),
		"stale timestamp":  headers(stale, sign("sign", stale, body)),
		"future timestamp": headers(future, sign("sign", future, body)),
		"bad timestamp":    headers("soon", sign("sign", "soon", body)),
		"no version":       headers(ts, sign("sign", ts, body)[3:]),
	} {
		require.ErrorIs(t, p.VerifyWebhook(src, body, h), credentials.ErrInvalidSignature, name)
	}
	tampered := headers(ts, sign("sign", ts, body))
	require.ErrorIs(t, p.VerifyWebhook(src, []byte("tampered"), tampered),
		credentials.ErrInvalidSignature)

	noSigning := credentials.Client{Secrets: map[string]string{"client_secret": "cs"}}
	require.ErrorIs(t,
		p.VerifyWebhook(credentials.Source{Client: noSigning},
			body, headers(ts, sign("", ts, body))),
		credentials.ErrInvalidSignature)
}

// Every org that connects through Habitat's Slack app shares its signing
// secret, so a signature alone doesn't say whose event it is. The provider
// reads the workspace an event names; the store refuses one that is not
// the connection's own.
func TestWebhookEventAccountIsTheEventsTeam(t *testing.T) {
	p := newProvider("slack.com")
	for name, c := range map[string]struct {
		body string
		want credentials.SourceAccountID
	}{
		"a workspace's own event": {
			`{"team_id":"T1","authorizations":[{"team_id":"T1","is_enterprise_install":false}]}`,
			"T1",
		},
		// In a channel shared between companies, or between workspaces of an
		// Enterprise organization, someone of T2 wrote what T1's app sees.
		"an event from another workspace": {
			`{"team_id":"T2","is_ext_shared_channel":true,"authorizations":[{"team_id":"T1"}]}`,
			"T1",
		},
		"an event for an organization with no workspace": {
			`{"team_id":"T1","authorizations":[{"enterprise_id":"E1","team_id":null}]}`, "",
		},
		// Slack names nobody who sees an event about the app itself.
		"an event about the app": {
			`{"team_id":"T1","event":{"type":"app_uninstalled"},"authorizations":[]}`, "T1",
		},
		"an event with no authorizations": {`{"team_id":"T1"}`, "T1"},
		"no workspace":                    {`{"type":"event_callback"}`, ""},
		"not json":                        {`team_id=T1`, ""},
	} {
		require.Equal(t, c.want, p.WebhookEventAccount([]byte(c.body)), name)
	}
}

func TestWebhookAccountIsTheWorkspaceID(t *testing.T) {
	p := newProvider("slack.com")
	require.Equal(
		t,
		credentials.SourceAccountID("T1"),
		p.WebhookAccount(credentials.Params{paramTeamID: "T1"}),
	)
	require.Empty(t, p.WebhookAccount(nil))
}

func TestHosts(t *testing.T) {
	hosts, err := New(Config{}).Hosts(nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"slack.com", "mcp.slack.com"}, hosts)
}

func TestRegisters(t *testing.T) {
	p := New(Config{})
	require.Equal(t, ID, p.ID)
	require.Equal(t, App, p.App)
	require.Equal(t, MCPURL, p.MCPURL)
	require.Equal(t, "Slack", p.Name)
	require.Nil(t, p.Exporter)
	_, err := credentials.NewRegistry(p)
	require.NoError(t, err)
}

func TestUserFlowAcceptsResponseWithoutOK(t *testing.T) {
	body := `{"access_token":"xoxp-1","token_type":"Bearer","user_id":"U1",
	"team":{"id":"T1","name":"Acme"}}`
	srv := tokenServer(t, "/api/oauth.v2.user.access", body)
	_, _, params, err := connect(t, srv, "did:plc:member")
	require.NoError(t, err)
	require.Equal(t, "Acme", params[credentials.AccountParam])
}

func TestCompleteRefusesErrorWithoutOK(t *testing.T) {
	srv := tokenServer(t, "/api/oauth.v2.user.access", `{"error":"invalid_grant"}`)
	_, _, _, err := connect(t, srv, "did:plc:member")
	var oe *credentials.OAuth2Error
	require.ErrorAs(t, err, &oe)
	require.Equal(t, "invalid_grant", oe.Code)
}

func TestSlackClientFormHasSigningSecret(t *testing.T) {
	f := New(Config{}).ClientForm
	require.NotNil(t, f)
	require.Contains(t, f.Fields(), credentials.Field{
		Name: SigningSecretKey, Label: "Signing secret", Secret: true, Optional: true,
	})
	got, err := f.Client(map[string]string{
		"client_id": "C123", "client_secret": "cs", SigningSecretKey: "sign",
	})
	require.NoError(t, err)
	require.Equal(t, client(t), got)
}

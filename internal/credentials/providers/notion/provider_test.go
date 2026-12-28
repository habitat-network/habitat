package notion

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

var now = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

const redirectURI = "https://pear.example/cb"

func client(t *testing.T) credentials.Client {
	t.Helper()
	return credentials.Client{
		ID: "C123", Secrets: map[string]string{helpers.ClientSecretKey: "cs"},
	}
}

// fakeNotion is Notion's token endpoint and users/me. It checks each token
// request's Basic auth and JSON body, and answers with token, or with
// tokenError when it is set.
type fakeNotion struct {
	srv *httptest.Server
	// token answers a token request; refresh answers a refresh.
	token, refresh string
	tokenStatus    int
	// me answers users/me; lastAuth is the Authorization it last saw.
	me       string
	lastAuth string
	// requests are the token requests' bodies.
	requests []map[string]string
}

func newFakeNotion(t *testing.T) *fakeNotion {
	t.Helper()
	f := &fakeNotion{tokenStatus: http.StatusOK}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/oauth/token":
			require.Equal(t, http.MethodPost, r.Method)
			require.Equal(t, "application/json", r.Header.Get("Content-Type"))
			require.Equal(t,
				"Basic "+base64.StdEncoding.EncodeToString([]byte("C123:cs")),
				r.Header.Get("Authorization"))
			var body map[string]string
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			f.requests = append(f.requests, body)
			w.WriteHeader(f.tokenStatus)
			if body["grant_type"] == "refresh_token" {
				_, _ = w.Write([]byte(f.refresh))
				return
			}
			_, _ = w.Write([]byte(f.token))
		case "/v1/users/me":
			f.lastAuth = r.Header.Get("Authorization")
			require.Equal(t, APIVersion, r.Header.Get("Notion-Version"))
			_, _ = w.Write([]byte(f.me))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeNotion) provider() credentials.Provider {
	return New(Config{Host: f.srv.Listener.Addr().String(), Now: func() time.Time { return now }})
}

// connect runs Begin then Complete against f as member, returning the
// authorize URL and Complete's results.
func (f *fakeNotion) connect(
	t *testing.T,
) (*url.URL, credentials.Credential, credentials.Params, error) {
	t.Helper()
	p := f.provider()
	authURL, flow, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
		State:       "st",
		RedirectURI: redirectURI,
		Member:      syntax.DID("did:plc:alice"),
		Client:      client(t),
	})
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	cred, params, err := p.Redirect.Complete(t.Context(), credentials.CompleteInput{
		Flow:        flow,
		RedirectURI: redirectURI,
		Callback:    url.Values{"code": {"code1"}, "state": {"st"}},
		Client:      client(t),
		HTTPClient:  f.srv.Client(),
	})
	return u, cred, params, err
}

const tokenAnswer = `{"access_token":"ntn_1","token_type":"bearer","refresh_token":"rt1",
	"bot_id":"bot-1","workspace_id":"ws-1","workspace_name":"Acme","workspace_icon":null,
	"owner":{"type":"user","user":{"object":"user","id":"u-1","name":"Alice",
	"person":{"email":"alice@acme.example"}}},"duplicated_template_id":null}`

func TestNotionConnect(t *testing.T) {
	f := newFakeNotion(t)
	f.token = tokenAnswer
	u, cred, params, err := f.connect(t)
	require.NoError(t, err)

	require.Equal(t, f.srv.Listener.Addr().String(), u.Host)
	require.Equal(t, "/v1/oauth/authorize", u.Path)
	q := u.Query()
	require.Equal(t, "C123", q.Get("client_id"))
	require.Equal(t, "code", q.Get("response_type"))
	require.Equal(t, "user", q.Get("owner"))
	require.Equal(t, redirectURI, q.Get("redirect_uri"))
	require.Equal(t, "st", q.Get("state"))
	require.False(t, q.Has("scope"))

	require.Equal(t, []map[string]string{{
		"grant_type": "authorization_code", "code": "code1", "redirect_uri": redirectURI,
	}}, f.requests)
	require.Equal(t, credentials.Params{
		credentials.AccountParam: "alice@acme.example",
		paramWorkspaceID:         "ws-1",
		paramWorkspaceName:       "Acme",
		paramBotID:               "bot-1",
	}, params)
	tok, err := helpers.DecodeOAuth2Token(cred)
	require.NoError(t, err)
	require.Equal(t, "ntn_1", tok.AccessToken)
	require.Equal(t, "rt1", tok.RefreshToken)
	require.True(t, cred.ExpiresAt.IsZero(), "Notion's tokens do not expire unless it says so")

	// The token goes out as a bearer token, whatever case Notion gave.
	req := httptest.NewRequest(http.MethodGet, "https://api.notion.com/v1/search", http.NoBody)
	require.NoError(t, f.provider().Authorizer.Authorize(req, credentials.Source{Credential: cred}))
	require.Equal(t, "Bearer ntn_1", req.Header.Get("Authorization"))
}

func TestNotionConnectExpiringToken(t *testing.T) {
	f := newFakeNotion(t)
	f.token = `{"access_token":"ntn_1","refresh_token":"rt1","expires_in":3600,"bot_id":"b"}`
	_, cred, _, err := f.connect(t)
	require.NoError(t, err)
	require.Equal(t, now.Add(time.Hour), cred.ExpiresAt)
}

func TestNotionConnectRefusesErrors(t *testing.T) {
	f := newFakeNotion(t)
	f.tokenStatus = http.StatusBadRequest
	f.token = `{"error":"invalid_grant","error_description":"secret detail"}`
	_, _, _, err := f.connect(t)
	var oe *credentials.OAuth2Error
	require.ErrorAs(t, err, &oe)
	require.Equal(t, "invalid_grant", oe.Code)
	require.NotContains(t, err.Error(), "secret detail")

	// A refused consent comes back on the callback.
	p := f.provider()
	_, _, err = p.Redirect.Complete(t.Context(), credentials.CompleteInput{
		Callback: url.Values{"error": {"access_denied"}}, Client: client(t),
		HTTPClient: f.srv.Client(),
	})
	require.ErrorAs(t, err, &oe)
	require.Equal(t, "access_denied", oe.Code)
}

func TestNotionRefresh(t *testing.T) {
	f := newFakeNotion(t)
	f.token = tokenAnswer
	_, cred, params, err := f.connect(t)
	require.NoError(t, err)

	f.refresh = `{"access_token":"ntn_2","refresh_token":"rt2","bot_id":"bot-1"}`
	p := f.provider()
	src := credentials.Source{Credential: cred, Params: params, Client: client(t)}
	got, err := p.Refresher.Refresh(t.Context(), f.srv.Client(), src)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"grant_type": "refresh_token", "refresh_token": "rt1"},
		f.requests[len(f.requests)-1])
	tok, err := helpers.DecodeOAuth2Token(got)
	require.NoError(t, err)
	require.Equal(t, "ntn_2", tok.AccessToken)
	require.Equal(t, "rt2", tok.RefreshToken)

	// A refused refresh token needs the member to connect again.
	f.tokenStatus = http.StatusBadRequest
	f.refresh = `{"error":"invalid_grant"}`
	_, err = p.Refresher.Refresh(t.Context(), f.srv.Client(), credentials.Source{
		Credential: got, Client: client(t),
	})
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
}

// authorized is a client that applies cred to every request, as the store's
// hook client does.
func authorized(
	p credentials.Provider,
	base *http.Client,
	cred credentials.Credential,
) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		if err := p.Authorizer.Authorize(r, credentials.Source{Credential: cred}); err != nil {
			return nil, err
		}
		return base.Transport.RoundTrip(r)
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNotionAccountFromUsersMe(t *testing.T) {
	f := newFakeNotion(t)
	// No email in the token response: the integration lacks the capability
	// to read it there, or Notion left it out.
	f.token = `{"access_token":"ntn_1","refresh_token":"rt1","bot_id":"bot-1",
		"workspace_id":"ws-1","owner":{"type":"user","user":{"object":"user","id":"u-1"}}}`
	f.me = `{"object":"user","id":"bot-1","type":"bot","bot":{"owner":{"type":"user",
		"user":{"object":"user","id":"u-1","person":{"email":"alice@acme.example"}}}}}`
	_, cred, params, err := f.connect(t)
	require.NoError(t, err)
	_, ok := params[credentials.AccountParam]
	require.False(t, ok)

	p := f.provider()
	got, err := p.AfterConnect.AfterConnect(
		t.Context(),
		authorized(p, f.srv.Client(), cred),
		params,
	)
	require.NoError(t, err)
	require.Equal(t, "alice@acme.example", got[credentials.AccountParam])
	require.Equal(t, "ws-1", got[paramWorkspaceID])
	require.Equal(t, "Bearer ntn_1", f.lastAuth)

	// An account already known is not asked for again.
	f.lastAuth = ""
	again, err := p.AfterConnect.AfterConnect(t.Context(), authorized(p, f.srv.Client(), cred), got)
	require.NoError(t, err)
	require.Equal(t, got, again)
	require.Empty(t, f.lastAuth)

	// No email anywhere: no account, and the connection still connects.
	f.me = `{"object":"user","id":"bot-1","type":"bot","bot":{}}`
	none, err := p.AfterConnect.AfterConnect(
		t.Context(),
		authorized(p, f.srv.Client(), cred),
		params,
	)
	require.NoError(t, err)
	_, ok = none[credentials.AccountParam]
	require.False(t, ok)
}

func TestNotionProvider(t *testing.T) {
	p := New(Config{})
	require.Equal(t, ID, p.ID)
	require.Equal(t, App, p.App)
	require.Equal(t, "Notion", p.Name)
	require.True(t, p.Shareable)
	require.Empty(t, p.MCPURL)
	hosts, err := p.Hosts(nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"api.notion.com"}, hosts)
	_, err = credentials.NewRegistry(p)
	require.NoError(t, err)
}

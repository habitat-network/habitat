package gong

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

const redirectURI = "https://pear.example/cb"

func client(t *testing.T) credentials.Client {
	t.Helper()
	secret, err := helpers.EncodeClientSecret("cs")
	require.NoError(t, err)
	return credentials.Client{ID: "C123", Secret: secret}
}

// fakeGong is Gong's token endpoint.
type fakeGong struct {
	srv    *httptest.Server
	token  string
	status int
	forms  []url.Values
	auths  []string
}

func newFakeGong(t *testing.T) *fakeGong {
	t.Helper()
	f := &fakeGong{status: http.StatusOK}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth2/generate-customer-token" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.forms = append(f.forms, r.PostForm)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(f.token))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGong) host() string { return f.srv.Listener.Addr().String() }

func (f *fakeGong) provider() credentials.Provider { return New(Config{Host: f.host()}) }

func (f *fakeGong) answer(access, refresh, baseURL string) string {
	return `{"access_token":"` + access + `","refresh_token":"` + refresh + `","expires_in":86400,
		"token_type":"Bearer","scope":"api:calls:read:basic","api_base_url_for_customer":"` + baseURL + `"}`
}

func (f *fakeGong) connect(
	t *testing.T,
) (*url.URL, credentials.Credential, credentials.Params, error) {
	t.Helper()
	p := f.provider()
	authURL, flow, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
		State: "st", RedirectURI: redirectURI, Client: client(t),
	})
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	cred, params, err := p.Redirect.Complete(t.Context(), credentials.CompleteInput{
		Flow: flow, RedirectURI: redirectURI, Client: client(t),
		Callback:   url.Values{"code": {"code1"}, "state": {"st"}},
		HTTPClient: f.srv.Client(),
	})
	return u, cred, params, err
}

func authorization(t *testing.T, p credentials.Provider, cred credentials.Credential) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "https://us-1.api.gong.io/v2/users", http.NoBody)
	require.NoError(t, p.Authorizer.Authorize(req, credentials.Source{Credential: cred}))
	return req.Header.Get("Authorization")
}

func TestGongConnectsWithOAuth(t *testing.T) {
	f := newFakeGong(t)
	f.token = f.answer("at1", "rt1", "https://"+f.host())
	u, cred, params, err := f.connect(t)
	require.NoError(t, err)

	require.Equal(t, "/oauth2/authorize", u.Path)
	require.Contains(t, u.Query().Get("scope"), "api:calls:read:transcript")
	require.NotContains(t, u.Query().Get("scope"), "write")
	require.Equal(t, []string{"Basic QzEyMzpjcw=="}, f.auths)
	require.Equal(t, "code1", f.forms[0].Get("code"))

	require.Equal(t, "https://"+f.host(), params[helpers.BaseURLParam])
	require.NotEmpty(t, params[credentials.AccountParam])
	require.False(t, cred.ExpiresAt.IsZero())
	hosts, err := f.provider().Hosts(params)
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	require.True(t, hosts[0].Matches(f.host()))
	require.Equal(t, "Bearer at1", authorization(t, f.provider(), cred))
}

func TestGongRefreshes(t *testing.T) {
	f := newFakeGong(t)
	f.token = f.answer("at1", "rt1", "https://"+f.host())
	_, cred, params, err := f.connect(t)
	require.NoError(t, err)

	f.token = f.answer("at2", "rt2", "https://"+f.host())
	p := f.provider()
	src := credentials.Source{Credential: cred, Params: params, Client: client(t)}
	got, err := p.Refresher.Refresh(t.Context(), f.srv.Client(), src)
	require.NoError(t, err)
	require.Equal(t, "rt1", f.forms[1].Get("refresh_token"))
	require.Equal(t, "Bearer at2", authorization(t, p, got))

	f.status = http.StatusBadRequest
	f.token = `{"error":"invalid_grant"}`
	_, err = p.Refresher.Refresh(t.Context(), f.srv.Client(), src)
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
}

func TestGongIsConnectedByTheOrgOnly(t *testing.T) {
	_, _, err := New(Config{}).Redirect.Begin(t.Context(), credentials.BeginInput{
		State:       "st",
		RedirectURI: redirectURI,
		Client:      client(t),
		Member:      syntax.DID("did:plc:alice"),
	})
	require.ErrorIs(t, err, ErrMember)
}

func TestGongRefusesHostsElsewhere(t *testing.T) {
	p := New(Config{})
	for _, base := range []string{
		"", "https://evil.example", "http://us-1.api.gong.io", "https://us-1.api.gong.io.evil.example",
		"https://api.gong.io.evil.example", "https://u@us-1.api.gong.io", "https://us-1.api.gong.io:8443",
	} {
		_, err := p.Hosts(credentials.Params{helpers.BaseURLParam: base})
		require.ErrorIs(t, err, ErrBaseURL, base)
	}

	// A token response naming another host never becomes a connection.
	f := newFakeGong(t)
	f.token = f.answer("at", "rt", "https://evil.example")
	_, _, _, err := f.connect(t)
	require.ErrorIs(t, err, ErrBaseURL)
}

func TestGongProviderRegisters(t *testing.T) {
	_, err := credentials.NewRegistry(New(Config{}))
	require.NoError(t, err)
}

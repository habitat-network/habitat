package salesforce

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

const redirectURI = "https://pear.example/cb"

func client(t *testing.T) credentials.Client {
	t.Helper()
	secret, err := helpers.EncodeClientSecret("cs")
	require.NoError(t, err)
	return credentials.Client{ID: "C123", Secret: secret}
}

// fakeSalesforce is Salesforce's token endpoint and userinfo.
type fakeSalesforce struct {
	srv *httptest.Server
	// token answers a token request, with tokenStatus.
	token       string
	tokenStatus int
	userinfo    string
	lastAuth    string
	forms       []url.Values
}

func newFakeSalesforce(t *testing.T) *fakeSalesforce {
	t.Helper()
	f := &fakeSalesforce{tokenStatus: http.StatusOK}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/services/oauth2/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.forms = append(f.forms, r.PostForm)
			w.WriteHeader(f.tokenStatus)
			_, _ = w.Write([]byte(f.token))
		case "/services/oauth2/userinfo":
			f.lastAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(f.userinfo))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSalesforce) host() string { return f.srv.Listener.Addr().String() }

func (f *fakeSalesforce) provider() credentials.Provider {
	return New(Config{Host: f.host(), Now: func() time.Time { return now }})
}

// answer is a token response, which has no expires_in: Salesforce sends none.
func (f *fakeSalesforce) answer(access, refresh string) string {
	out := `{"access_token":"` + access + `","token_type":"Bearer","issued_at":"1792670400000",
		"signature":"sig","scope":"api refresh_token openid","instance_url":"https://` + f.host() + `",
		"id":"https://login.salesforce.com/id/00Dxx0000001gPLEAY/005xx000001SwiUAAS"`
	if refresh != "" {
		out += `,"refresh_token":"` + refresh + `"`
	}
	return out + `}`
}

func (f *fakeSalesforce) connect(
	t *testing.T,
	params credentials.Params,
) (*url.URL, credentials.Credential, credentials.Params, error) {
	t.Helper()
	p := f.provider()
	authURL, flow, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
		State: "st", RedirectURI: redirectURI, Client: client(t), Params: params,
	})
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	cred, got, err := p.Redirect.Complete(t.Context(), credentials.CompleteInput{
		Flow: flow, RedirectURI: redirectURI, Client: client(t), Params: params,
		Callback:   url.Values{"code": {"code1"}, "state": {"st"}},
		HTTPClient: f.srv.Client(),
	})
	return u, cred, got, err
}

func TestSalesforceConnects(t *testing.T) {
	f := newFakeSalesforce(t)
	f.token = f.answer("at1", "rt1")
	u, cred, params, err := f.connect(t, nil)
	require.NoError(t, err)

	require.Equal(t, f.host(), u.Host)
	require.Equal(t, "/services/oauth2/authorize", u.Path)
	require.Equal(t, "api refresh_token openid", u.Query().Get("scope"))
	require.Equal(t, "S256", u.Query().Get("code_challenge_method"))
	require.Len(t, f.forms, 1)
	require.Equal(t, "code1", f.forms[0].Get("code"))
	require.NotEmpty(t, f.forms[0].Get("code_verifier"))

	require.Equal(t, credentials.Params{
		InstanceURLParam: "https://" + f.host(), OrgIDParam: "00Dxx0000001gPLEAY",
	}, params)
	// The store refreshes only credentials that expire, so one must be set
	// though Salesforce names none.
	require.Equal(t, now.Add(tokenLifetime), cred.ExpiresAt)

	hosts, err := f.provider().Hosts(params)
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	require.True(t, hosts[0].Matches(f.host()))

	req := httptest.NewRequest(http.MethodGet, "https://acme.my.salesforce.com/x", http.NoBody)
	require.NoError(t, f.provider().Authorizer.Authorize(req, credentials.Source{Credential: cred}))
	require.Equal(t, "Bearer at1", req.Header.Get("Authorization"))
}

func TestSalesforceRefreshes(t *testing.T) {
	f := newFakeSalesforce(t)
	f.token = f.answer("at1", "rt1")
	_, cred, params, err := f.connect(t, nil)
	require.NoError(t, err)

	f.token = f.answer("at2", "")
	p := f.provider()
	src := credentials.Source{Credential: cred, Params: params, Client: client(t)}
	got, err := p.Refresher.Refresh(t.Context(), f.srv.Client(), src)
	require.NoError(t, err)
	require.Equal(t, "rt1", f.forms[1].Get("refresh_token"))
	tok, err := helpers.DecodeOAuth2Token(got)
	require.NoError(t, err)
	require.Equal(t, "at2", tok.AccessToken)
	require.Equal(t, "rt1", tok.RefreshToken, "kept when Salesforce does not rotate it")
	require.Equal(t, now.Add(tokenLifetime), got.ExpiresAt)

	f.tokenStatus = http.StatusBadRequest
	f.token = `{"error":"invalid_grant","error_description":"expired access/refresh token"}`
	_, err = p.Refresher.Refresh(t.Context(), f.srv.Client(), src)
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
}

func TestSalesforceReadsTheAccount(t *testing.T) {
	f := newFakeSalesforce(t)
	f.token = f.answer("at1", "rt1")
	_, cred, params, err := f.connect(t, nil)
	require.NoError(t, err)
	p := f.provider()
	hc := &http.Client{Transport: authorizing{p: p, cred: cred, base: f.srv.Client().Transport}}

	f.userinfo = `{"preferred_username":"admin@acme.example.prod","email":"ada@acme.example"}`
	got, err := p.AfterConnect.AfterConnect(t.Context(), hc, params)
	require.NoError(t, err)
	require.Equal(t, "admin@acme.example.prod", got[credentials.AccountParam])
	require.Equal(t, params[InstanceURLParam], got[InstanceURLParam])
	require.Equal(t, "Bearer at1", f.lastAuth)
	require.NotContains(t, params, credentials.AccountParam, "the input is not changed")
}

type authorizing struct {
	p    credentials.Provider
	cred credentials.Credential
	base http.RoundTripper
}

func (a authorizing) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if err := a.p.Authorizer.Authorize(r, credentials.Source{Credential: a.cred}); err != nil {
		return nil, err
	}
	return a.base.RoundTrip(r)
}

func TestSalesforceLoginHost(t *testing.T) {
	p := New(Config{})
	for _, tt := range []struct {
		name, param, want string
	}{
		{"production by default", "", "login.salesforce.com"},
		{"a sandbox", "test.salesforce.com", "test.salesforce.com"},
		{"a My Domain", "Acme.my.salesforce.com", "acme.my.salesforce.com"},
		{"a sandbox's My Domain", "acme--dev.sandbox.my.salesforce.com", "acme--dev.sandbox.my.salesforce.com"},
		{"another site", "evil.example", ""},
		{"a lookalike", "evilsalesforce.com", ""},
		{"a path", "evil.example/.salesforce.com", ""},
		{"a user", "a@b.salesforce.com", ""},
		{"a port", "acme.my.salesforce.com:8443", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			authURL, _, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
				State: "st", RedirectURI: redirectURI, Client: client(t),
				Params: credentials.Params{credentials.LoginHostParam: tt.param},
			})
			if tt.want == "" {
				require.ErrorIs(t, err, ErrHost)
				require.ErrorIs(t, p.CheckLoginHost(tt.param), ErrHost)
				return
			}
			require.NoError(t, err)
			require.NoError(t, p.CheckLoginHost(tt.param))
			u, err := url.Parse(authURL)
			require.NoError(t, err)
			require.Equal(t, tt.want, u.Host)
		})
	}
}

func TestSalesforceRefusesInstancesElsewhere(t *testing.T) {
	p := New(Config{})
	for _, instance := range []string{
		"", "https://evil.example", "http://acme.my.salesforce.com",
		"https://salesforce.com.evil.example", "https://u@acme.my.salesforce.com",
	} {
		_, err := p.Hosts(credentials.Params{InstanceURLParam: instance})
		require.ErrorIs(t, err, ErrHost, instance)
	}
	hosts, err := p.Hosts(credentials.Params{InstanceURLParam: "https://acme.my.salesforce.com"})
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"acme.my.salesforce.com"}, hosts)

	// A token response naming another host never becomes a connection.
	f := newFakeSalesforce(t)
	f.token = `{"access_token":"at","token_type":"Bearer","instance_url":"https://evil.example"}`
	_, _, _, err = f.connect(t, nil)
	require.ErrorIs(t, err, ErrHost)
}

func TestSalesforceProviderRegisters(t *testing.T) {
	p := New(Config{})
	_, err := credentials.NewRegistry(p)
	require.NoError(t, err)
	// Members share their connections with the org's connectors.
	require.True(t, p.Shareable)
}

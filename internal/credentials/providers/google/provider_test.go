package google_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	"github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	kvtestutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

const (
	org    = syntax.DID("did:plc:org")
	alice  = syntax.DID("did:plc:alice")
	cbURL  = "https://pear.example/cb"
	client = "habitat-google"
)

func TestProvidersRegister(t *testing.T) {
	ps := google.Providers(google.Config{})
	_, err := credentials.NewRegistry(ps...)
	require.NoError(t, err)

	mcpURLs := map[credentials.ProviderID]string{}
	names := map[credentials.ProviderID]string{}
	for _, p := range ps {
		require.Equal(t, google.App, p.App, p.ID)
		require.NotNil(t, p.Redirect, p.ID)
		require.NotNil(t, p.Refresher, p.ID)
		require.NotNil(t, p.Exporter, p.ID)
		require.NotNil(t, p.AfterConnect, p.ID)
		mcpURLs[p.ID] = p.MCPURL
		names[p.ID] = p.Name
	}
	require.Equal(t, map[credentials.ProviderID]string{
		google.Drive:    "https://drivemcp.googleapis.com/mcp/v1",
		google.Calendar: "https://calendarmcp.googleapis.com/mcp/v1",
		google.Mail:     "https://gmailmcp.googleapis.com/mcp/v1",
		google.Cloud:    "https://cloudcli.googleapis.com/mcp",
	}, mcpURLs)
	require.Equal(t, map[credentials.ProviderID]string{
		google.Drive:    "Google Drive",
		google.Calendar: "Google Calendar",
		google.Mail:     "Gmail",
		google.Cloud:    "Google Cloud",
	}, names)
}

func TestGoogleProductsShareOneClientForm(t *testing.T) {
	ps := google.Providers(google.Config{})
	require.NotEmpty(t, ps)
	for _, p := range ps {
		require.NotNil(t, p.ClientForm, p.ID)
		require.Equal(t, helpers.OAuth2ClientForm{}, p.ClientForm, p.ID)
	}
}

func TestScopesOfEachProduct(t *testing.T) {
	for _, tc := range []struct {
		id           credentials.ProviderID
		org          []string
		apiHost, mcp string
	}{
		{
			id: google.Drive,
			org: []string{"openid", "email",
				"https://www.googleapis.com/auth/drive.readonly",
				"https://www.googleapis.com/auth/drive.file"},
			apiHost: "www.googleapis.com",
			mcp:     "drivemcp.googleapis.com",
		},
		{
			id: google.Calendar,
			org: []string{"openid", "email",
				"https://www.googleapis.com/auth/calendar.calendarlist.readonly",
				"https://www.googleapis.com/auth/calendar.events.freebusy",
				"https://www.googleapis.com/auth/calendar.events.readonly",
				"https://www.googleapis.com/auth/calendar.events"},
			apiHost: "www.googleapis.com",
			mcp:     "calendarmcp.googleapis.com",
		},
		{
			id: google.Mail,
			org: []string{"openid", "email",
				"https://www.googleapis.com/auth/gmail.readonly",
				"https://www.googleapis.com/auth/gmail.compose",
				"https://www.googleapis.com/auth/gmail.modify"},
			apiHost: "gmail.googleapis.com",
			mcp:     "gmailmcp.googleapis.com",
		},
		{
			id: google.Cloud,
			org: []string{"openid", "email",
				"https://www.googleapis.com/auth/cloud-platform"},
			apiHost: "cloudcli.googleapis.com",
			mcp:     "cloudcli.googleapis.com",
		},
	} {
		t.Run(string(tc.id), func(t *testing.T) {
			p := provider(t, tc.id)
			for _, owner := range []syntax.DID{"", alice} {
				u, _, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
					State: "st", RedirectURI: cbURL, Member: owner,
					Client: credentials.Client{ID: client},
				})
				require.NoError(t, err)
				parsed, err := url.Parse(u)
				require.NoError(t, err)
				require.Equal(t, "accounts.google.com", parsed.Host)
				require.Equal(t, "/o/oauth2/v2/auth", parsed.Path)
				q := parsed.Query()
				// The org and member scopes of every product are the same.
				require.Equal(t, tc.org, strings.Fields(q.Get("scope")), owner)
				require.Equal(t, "offline", q.Get("access_type"))
				require.Equal(t, "consent", q.Get("prompt"))
				require.Equal(t, client, q.Get("client_id"))
				require.Equal(t, "st", q.Get("state"))
			}
			hosts, err := p.Hosts(nil)
			require.NoError(t, err)
			for _, h := range []string{tc.apiHost, tc.mcp} {
				require.True(t, matches(hosts, h), h)
			}
			require.False(t, matches(hosts, "oauth2.googleapis.com"))
		})
	}
}

// With Config.Directory an org's Drive connection serves a connector, which
// also reads the domain's users and groups. Nobody else is asked for that.
func TestDirectoryScopesAreAskedOfAnOrgsDriveAlone(t *testing.T) {
	directory := []string{
		"https://www.googleapis.com/auth/admin.directory.group.member.readonly",
		"https://www.googleapis.com/auth/admin.directory.user.readonly",
	}
	for _, p := range google.Providers(google.Config{Directory: true}) {
		for _, owner := range []syntax.DID{"", alice} {
			u, _, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
				State: "st", RedirectURI: cbURL, Member: owner,
				Client: credentials.Client{ID: client},
			})
			require.NoError(t, err)
			parsed, err := url.Parse(u)
			require.NoError(t, err)
			scopes := strings.Fields(parsed.Query().Get("scope"))
			require.Contains(t, scopes, "openid")
			if p.ID == google.Drive && owner == "" {
				require.Subset(t, scopes, directory)
				require.Contains(t, scopes, "https://www.googleapis.com/auth/drive.readonly")
			} else {
				require.NotContains(t, strings.Join(scopes, " "), "admin.directory", p.ID)
			}
		}
	}
}

func TestFakeHostServesEverything(t *testing.T) {
	for _, p := range google.Providers(google.Config{Host: "fakegoogle.test"}) {
		u, _, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
			State: "st", RedirectURI: cbURL, Client: credentials.Client{ID: client},
		})
		require.NoError(t, err)
		parsed, err := url.Parse(u)
		require.NoError(t, err)
		require.Equal(t, "fakegoogle.test", parsed.Host, p.ID)
		hosts, err := p.Hosts(nil)
		require.NoError(t, err)
		require.Equal(t, []credentials.HostRule{"fakegoogle.test"}, hosts, p.ID)
		require.Empty(t, p.MCPURL, p.ID)
	}
}

func TestTwoProductsTwoConnections(t *testing.T) {
	g := newFakeGoogle(t)
	s := newStore(t, g)

	drive := connect(t, s, google.Drive, "drive")
	cal := connect(t, s, google.Calendar, "calendar")
	require.NotEqual(t, drive.ID, cal.ID)
	require.Equal(t, google.Drive, drive.Provider)
	require.Equal(t, google.Calendar, cal.Provider)

	require.Equal(t, []string{client, client}, g.exchangeClients())
	list, err := s.ListConnections(t.Context(), org, "")
	require.NoError(t, err)
	require.Len(t, list, 2)

}

func TestAccountIsEmail(t *testing.T) {
	g := newFakeGoogle(t)
	s := newStore(t, g)
	conn := connect(t, s, google.Mail, "mail")
	require.Equal(t, "alice@example.com", conn.Account)
	require.NotContains(t, conn.Params, credentials.AccountParam)
	// The userinfo request carried the new connection's token.
	require.Equal(t, "Bearer access-1", g.userinfoAuth())
}

func TestAccountNeedsEmail(t *testing.T) {
	g := newFakeGoogle(t)
	g.email = ""
	s := newStore(t, g)
	authURL, err := s.StartConnection(t.Context(), credentials.ConnectInput{
		Org: org, Provider: google.Drive, Name: "drive", Actor: alice,
	}, cbURL)
	require.NoError(t, err)
	state := stateOf(t, authURL)
	_, err = s.CompleteConnection(t.Context(), alice, state, url.Values{
		"code": {"code"}, "state": {state},
	})
	require.Error(t, err)
}

func provider(t *testing.T, id credentials.ProviderID) credentials.Provider {
	t.Helper()
	for _, p := range google.Providers(google.Config{}) {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("no provider %s", id)
	return credentials.Provider{}
}

func matches(rules []credentials.HostRule, host string) bool {
	for _, r := range rules {
		if r.Matches(host) {
			return true
		}
	}
	return false
}

// fakeGoogle serves Google's token and userinfo endpoints, whatever host a
// request names.
type fakeGoogle struct {
	srv   *httptest.Server
	email string

	mu      sync.Mutex
	clients []string
	authz   string
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	t.Helper()
	g := &fakeGoogle{email: "alice@example.com"}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGoogle) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.Host + r.URL.Path {
	case "oauth2.googleapis.com/token":
		_ = r.ParseForm()
		g.clients = append(g.clients, r.PostForm.Get("client_id"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access-1",
			"refresh_token": "refresh-1",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	case "openidconnect.googleapis.com/v1/userinfo":
		g.authz = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sub": "1", "email": g.email, "email_verified": g.email != "",
		})
	default:
		http.NotFound(w, r)
	}
}

func (g *fakeGoogle) exchangeClients() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.clients
}

func (g *fakeGoogle) userinfoAuth() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.authz
}

// RoundTrip sends every request to the fake, keeping its Host.
func (g *fakeGoogle) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.Host = req.URL.Host
	out.URL.Scheme = "http"
	out.URL.Host = g.srv.Listener.Addr().String()
	return http.DefaultTransport.RoundTrip(out)
}

func newStore(t *testing.T, g *fakeGoogle) *credentials.Store {
	t.Helper()
	reg, err := credentials.NewRegistry(google.Providers(google.Config{})...)
	require.NoError(t, err)
	hc := &http.Client{Transport: g}
	s, err := credentials.NewStore(
		testutil.NewDB(t, credentials.Models()),
		encrypt.TestSealer(t),
		kvtestutil.NewEncrypted(t),
		reg,
		credentials.WithClients(map[credentials.AppID]credentials.Client{
			google.App: {ID: client, Secrets: map[string]string{
				helpers.ClientSecretKey: "habitat-5ecret",
			}},
		}),
		credentials.WithHTTPClients(hc, hc),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	return s
}

// connect connects an org connection of id through a redirect flow.
func connect(
	t *testing.T,
	s *credentials.Store,
	id credentials.ProviderID,
	name string,
) credentials.Connection {
	t.Helper()
	authURL, err := s.StartConnection(t.Context(), credentials.ConnectInput{
		Org: org, Provider: id, Name: name, Actor: alice,
	}, cbURL)
	require.NoError(t, err)
	state := stateOf(t, authURL)
	conn, err := s.CompleteConnection(t.Context(), alice, state, url.Values{
		"code": {"code"}, "state": {state},
	})
	require.NoError(t, err)
	return conn
}

func stateOf(t *testing.T, authURL string) string {
	t.Helper()
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	return u.Query().Get("state")
}

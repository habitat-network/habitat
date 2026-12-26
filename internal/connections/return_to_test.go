package connections

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidReturn(t *testing.T) {
	const appClient = "return-app"
	clients := &fakeClients{uris: map[string][]string{
		appClient: {
			"https://app.example/callback",
			"https://ported.example:8443/callback",
			"http://127.0.0.1:4000/callback",
			"http://localhost/callback",
			"http://[::1]/callback",
			"http://plain.example/callback",
			"com.example.app:/callback",
		},
	}}
	s := &Service{
		roles:        pageRoles{apps: []string{appClient, "return-gone-app"}},
		redirectURIs: clients.redirectURIs,
	}

	tests := []struct {
		name     string
		clientID string // appClient if empty
		returnTo string
		want     string
	}{
		{
			name:     "same origin, different path",
			returnTo: "https://app.example/settings?tab=1",
			want:     "https://app.example/settings?tab=1",
		},
		{
			name:     "fragment kept",
			returnTo: "https://app.example/settings#connections",
			want:     "https://app.example/settings#connections",
		},
		{
			name:     "upper-case scheme and host",
			returnTo: "HTTPS://APP.Example/x",
			want:     "https://APP.Example/x",
		},
		{
			name:     "registered port",
			returnTo: "https://ported.example:8443/x",
			want:     "https://ported.example:8443/x",
		},
		{
			name:     "http on an IPv4 loopback",
			returnTo: "http://127.0.0.1:4000/x",
			want:     "http://127.0.0.1:4000/x",
		},
		{name: "http on localhost", returnTo: "http://localhost/x", want: "http://localhost/x"},
		{name: "http on an IPv6 loopback", returnTo: "http://[::1]/x", want: "http://[::1]/x"},
		{
			// Writing the URL again loses the %2F, but not the origin.
			name:     "escaped slash and a space in the path",
			returnTo: "https://app.example/%2F%2Fevil.example/a b",
			want:     "https://app.example///evil.example/a%20b",
		},
		{
			name:     "escaped slash and a non-ASCII byte in the path",
			returnTo: "https://app.example/%2F..%2Fé",
			want:     "https://app.example//../%C3%A9",
		},
		{
			name:     "backslash in the path",
			returnTo: `https://app.example/\evil.example`,
			want:     "https://app.example/%5Cevil.example",
		},

		{name: "another origin", returnTo: "https://evil.example/settings"},
		{name: "host that starts with the app's", returnTo: "https://app.example.evil.example/"},
		{name: "subdomain", returnTo: "https://sub.app.example/"},
		{name: "trailing dot", returnTo: "https://app.example./"},
		{name: "another port", returnTo: "https://app.example:8443/"},
		{name: "missing port", returnTo: "https://ported.example/"},
		{name: "another scheme", returnTo: "http://app.example/"},
		{name: "http off loopback, though registered", returnTo: "http://plain.example/x"},
		{name: "custom scheme, though registered", returnTo: "com.example.app:/callback"},
		{
			name:     "an app that can't be looked up",
			clientID: "return-gone-app",
			returnTo: "https://app.example/",
		},
		{
			name:     "an app the org doesn't use",
			clientID: "return-unused-app",
			returnTo: "https://app.example/",
		},
		{name: "no client_id", clientID: " ", returnTo: "https://app.example/"},
		{name: "userinfo", returnTo: "https://user@app.example/"},
		{name: "empty userinfo", returnTo: "https://@app.example/"},
		{name: "backslash before an @", returnTo: `https://app.example\@evil.example/`},
		{name: "backslash after the host", returnTo: `https://app.example\.evil.example/`},
		{name: "backslashes for slashes", returnTo: `https:\\app.example\`},
		{name: "scheme-relative", returnTo: "//app.example/"},
		{name: "opaque", returnTo: "https:app.example"},
		{name: "non-ASCII host", returnTo: "https://app.examplé/"},
		{name: "javascript", returnTo: "javascript:alert(1)"},
		{name: "empty", returnTo: ""},
		{name: "relative", returnTo: "/relative"},
		{name: "control character", returnTo: "https://app.example/\n"},
		{name: "unparseable", returnTo: "https://app.example/%zz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clientID := tt.clientID
			if clientID == "" {
				clientID = appClient
			}
			got := s.validReturn(t.Context(), testGroup, strings.TrimSpace(clientID), tt.returnTo)
			require.Equal(t, tt.want, got)
			if got == "" {
				return
			}
			// What is finally sent stays on the origin that was approved.
			approved, err := url.Parse(got)
			require.NoError(t, err)
			sent, err := url.Parse(finishURL(got, "c1", "slack.com", ""))
			require.NoError(t, err)
			require.Equal(t, approved.Scheme, sent.Scheme)
			require.Equal(t, approved.Host, sent.Host)
			require.Equal(t, approved.EscapedPath(), sent.EscapedPath())
		})
	}
}

// Anyone can put any client in a link, so only one the org uses is looked up.
func TestValidReturnLooksUpOnlyUsedApps(t *testing.T) {
	for name, tc := range map[string]struct {
		roles   pageRoles
		want    string
		lookups int
	}{
		"no app-access record": {pageRoles{}, "", 0},
		"records unreadable": {
			pageRoles{apps: []string{testApp}, appsErr: errors.New("db is down")}, "", 0,
		},
		"a record": {pageRoles{apps: []string{testApp}}, appReturn, 1},
	} {
		t.Run(name, func(t *testing.T) {
			clients := &fakeClients{uris: map[string][]string{testApp: {appReturn}}}
			s := &Service{roles: tc.roles, redirectURIs: clients.redirectURIs}

			require.Equal(t, tc.want, s.validReturn(t.Context(), testGroup, testApp, appReturn))
			require.Equal(t, tc.lookups, clients.lookups[testApp])
		})
	}
}

func TestFinishURL(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "success",
			got:  finishURL("https://app.example/x", "c1", "slack.com", ""),
			want: "https://app.example/x?connection=c1&provider=slack.com",
		},
		{
			name: "nowhere to return to",
			got:  finishURL("", "c1", "slack.com", ""),
			want: "",
		},
		{
			name: "success without a connection",
			got:  finishURL("https://app.example/x", "", "slack.com", ""),
			want: "https://app.example/x?provider=slack.com",
		},
		{
			name: "success with neither connection nor provider",
			got:  finishURL("https://app.example/x?keep=1", "", "", ""),
			want: "https://app.example/x?keep=1",
		},
		{
			name: "failure",
			got:  finishURL("https://app.example/x", "c1", "", returnDenied),
			want: "https://app.example/x?error=denied",
		},
		{
			name: "the app's keys are replaced",
			got: finishURL(
				"https://app.example/x?connection=x&provider=p&error=y&keep=1#frag",
				"c1", "slack.com", "",
			),
			want: "https://app.example/x?connection=c1&keep=1&provider=slack.com#frag",
		},
		{
			name: "the app's keys are removed",
			got: finishURL(
				"https://app.example/x?connection=x&provider=p&keep=1", "", "", returnCancelled,
			),
			want: "https://app.example/x?error=cancelled&keep=1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.got)
		})
	}
}

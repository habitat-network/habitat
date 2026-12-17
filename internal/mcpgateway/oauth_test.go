package mcpgateway

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestServerURLPattern(t *testing.T) {
	for u, want := range map[string]bool{
		"https://mcp.example.com":         true,
		"https://mcp.example.com/mcp?x=1": true,
		"http://localhost:8080/mcp":       true,
		"https://u:p@mcp.example.com/mcp": false,
		"ftp://mcp.example.com":           false,
		"https:///mcp":                    false,
		"https://mcp.example.com/a b":     false,
	} {
		require.Equal(t, want, serverURLPattern.MatchString(u), u)
	}
}

func TestAuthorizationURLRequestsRefreshToken(t *testing.T) {
	cfg := &oauthConfig{
		Resource: "https://mcp.example.com",
		AuthURL:  "https://auth.example.com/authorize",
		ClientID: "client",
	}
	u, err := url.Parse(cfg.authorizationURL("https://pear.example.com/cb", "state", "verifier"))
	require.NoError(t, err)
	q := u.Query()
	require.Equal(t, "offline", q.Get("access_type"))
	require.Equal(t, "consent", q.Get("prompt"))
	require.Equal(t, "https://mcp.example.com", q.Get("resource"))
	require.Equal(t, "S256", q.Get("code_challenge_method"))
}

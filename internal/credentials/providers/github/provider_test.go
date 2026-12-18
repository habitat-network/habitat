package github_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/github"
)

func TestProviderFields(t *testing.T) {
	p := github.New()
	require.Equal(t, credentials.ProviderID("github.com"), p.ID)
	require.Equal(t, "GitHub", p.Name)
	require.Empty(t, p.App)
	require.Equal(t, "https://api.githubcopilot.com/mcp/", p.MCPURL)
	require.Nil(t, p.Redirect)
	require.Equal(
		t,
		[]credentials.Field{{Name: "token", Label: "Personal access token", Secret: true}},
		p.Form.Fields(),
	)
	hosts, err := p.Hosts(nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"api.github.com", "api.githubcopilot.com"}, hosts)
	_, err = credentials.NewRegistry(p)
	require.NoError(t, err)
}

func TestProviderSubmitAndAuthorize(t *testing.T) {
	p := github.New()
	_, _, err := p.Form.Submit(t.Context(), map[string]string{}, credentials.Client{})
	require.Error(t, err)
	cred, params, err := p.Form.Submit(
		t.Context(), map[string]string{"token": "ghp_1"}, credentials.Client{},
	)
	require.NoError(t, err)
	require.Empty(t, params)

	r, err := http.NewRequest(http.MethodGet, "https://api.github.com/user", http.NoBody)
	require.NoError(t, err)
	require.NoError(t, p.Authorizer.Authorize(r, credentials.Source{Credential: cred}))
	require.Equal(t, "Bearer ghp_1", r.Header.Get("Authorization"))
}

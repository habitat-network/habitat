package helpers_test

import (
	"net/http"
	"testing"

	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/mcpgateway/mcpgatewaytest"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestDiscoverMCPOAuthRegistersClient(t *testing.T) {
	srv := mcpgatewaytest.New(t)
	ep, client, err := helpers.DiscoverMCPOAuth(
		t.Context(), http.DefaultClient, srv.URL, "https://pear.example.com/cb", nil,
	)
	require.NoError(t, err)
	require.Equal(t, srv.Issuer, ep.Issuer)
	require.NotEmpty(t, ep.AuthURL)
	require.NotEmpty(t, ep.TokenURL)
	require.NotEmpty(t, ep.Resource)
	require.NotEmpty(t, client.ID)
	require.NotEqual(t, oauth2.AuthStyleAutoDetect, ep.AuthStyle)
}

func TestDiscoverMCPOAuthPreregistered(t *testing.T) {
	srv := mcpgatewaytest.New(t, mcpgatewaytest.WithoutDCR())
	pre := &helpers.MCPOAuthClient{ID: "id", Secret: "secret"}
	ep, client, err := helpers.DiscoverMCPOAuth(
		t.Context(), http.DefaultClient, srv.URL, "https://pear.example.com/cb", pre,
	)
	require.NoError(t, err)
	require.Equal(t, *pre, client)
	require.NotEmpty(t, ep.TokenURL)
}

func TestDiscoverMCPOAuthNeedsClientWithoutDCR(t *testing.T) {
	srv := mcpgatewaytest.New(t, mcpgatewaytest.WithoutDCR())
	_, _, err := helpers.DiscoverMCPOAuth(
		t.Context(), http.DefaultClient, srv.URL, "https://pear.example.com/cb", nil,
	)
	require.ErrorIs(t, err, helpers.ErrMCPOAuthDiscovery)
}

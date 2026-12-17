package openai_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/openai"
	"github.com/stretchr/testify/require"
)

func TestProviderHosts(t *testing.T) {
	got, err := openai.New().Hosts(nil, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"api.openai.com"}, got)

	got, err = openai.New().
		Hosts(credentials.Params{"baseUrl": "https://proxy.example.com/v1"}, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"proxy.example.com"}, got)
}

func TestProviderHostsPortAndInvalid(t *testing.T) {
	got, err := openai.New().Hosts(credentials.Params{"baseUrl": "http://10.0.0.5:8080/v1"}, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"10.0.0.5"}, got)

	for _, bad := range []string{"proxy.example.com", "ftp://proxy.example.com", "https://u:p@proxy.example.com"} {
		_, err := openai.New().Hosts(credentials.Params{"baseUrl": bad}, nil)
		require.Error(t, err, bad)
	}
}

func TestProviderAuthorize(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://x.example.com", http.NoBody)
	err := openai.New().Authorize(
		r,
		credentials.Source{Credential: credentials.Credential{Data: []byte("sk-1")}},
	)
	require.NoError(t, err)
	require.Equal(t, "Bearer sk-1", r.Header.Get("Authorization"))
}

func TestProviderAuthorizeConfigOverride(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://x.example.com", http.NoBody)
	err := openai.New().Authorize(r, credentials.Source{
		Credential: credentials.Credential{Data: []byte("sk-1")},
		Integration: credentials.IntegrationConfig{
			Config: credentials.Params{"header": "X-Custom", "format": "Token %s"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "Token sk-1", r.Header.Get("X-Custom"))
	require.Empty(t, r.Header.Get("Authorization"))
}

func TestProviderSubmit(t *testing.T) {
	p := openai.New()
	fc, ok := p.(credentials.FormConnector)
	require.True(t, ok)
	ctx := context.Background()

	_, _, err := fc.Submit(ctx, map[string]string{}, credentials.IntegrationConfig{})
	require.Error(t, err)

	cred, params, err := fc.Submit(
		ctx,
		map[string]string{"apiKey": "k"},
		credentials.IntegrationConfig{},
	)
	require.NoError(t, err)
	require.Equal(t, "k", string(cred.Data))
	require.Empty(t, params)

	_, params, err = fc.Submit(
		ctx,
		map[string]string{"apiKey": "k", "baseUrl": "https://p.example.com"},
		credentials.IntegrationConfig{},
	)
	require.NoError(t, err)
	require.Equal(t, credentials.Params{"baseUrl": "https://p.example.com"}, params)

	_, _, err = fc.Submit(
		ctx,
		map[string]string{"apiKey": "k", "baseUrl": "nope"},
		credentials.IntegrationConfig{},
	)
	require.Error(t, err)
}

func TestProviderIDAndFields(t *testing.T) {
	p := openai.New()
	require.Equal(t, credentials.ProviderID("openai.com"), p.ID())
	fc, ok := p.(credentials.FormConnector)
	require.True(t, ok)
	fields := map[string]credentials.Field{}
	for _, f := range fc.Fields() {
		fields[f.Name] = f
	}
	require.False(t, fields["apiKey"].Optional)
	require.True(t, fields["baseUrl"].Optional)
}

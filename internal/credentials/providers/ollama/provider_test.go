package ollama_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/ollama"
	"github.com/stretchr/testify/require"
)

func TestProviderHosts(t *testing.T) {
	_, err := ollama.New().Hosts(nil, nil)
	require.Error(t, err)

	for baseURL, want := range map[string][]credentials.HostRule{
		"http://10.0.0.5:11434":  {"10.0.0.5"},
		"http://localhost:11434": {"localhost"},
		"http://[::1]:11434":     {"::1", "[::1]"},
	} {
		got, err := ollama.New().Hosts(credentials.Params{"baseUrl": baseURL}, nil)
		require.NoError(t, err, baseURL)
		require.Equal(t, want, got, baseURL)
	}
}

// The rules match the host of a request URL as the store sees it.
func TestProviderHostsMatchRequestHosts(t *testing.T) {
	for baseURL, reqHosts := range map[string][]string{
		"http://10.0.0.5:11434":  {"10.0.0.5:11434", "10.0.0.5"},
		"http://[::1]:11434":     {"[::1]:11434", "[::1]"},
		"https://API.example.io": {"api.example.io", "api.example.io:443"},
	} {
		rs, err := ollama.New().Hosts(credentials.Params{"baseUrl": baseURL}, nil)
		require.NoError(t, err)
		for _, h := range reqHosts {
			require.True(t, anyMatch(rs, h), "%s vs %s", baseURL, h)
		}
		require.False(t, anyMatch(rs, "evil.example.com"))
	}
}

func anyMatch(rs []credentials.HostRule, host string) bool {
	for _, r := range rs {
		if r.Matches(host) {
			return true
		}
	}
	return false
}

func TestProviderAuthorize(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://x.example.com", http.NoBody)
	err := ollama.New().Authorize(
		r,
		credentials.Source{Credential: credentials.Credential{Data: []byte("sk-1")}},
	)
	require.NoError(t, err)
	require.Equal(t, "Bearer sk-1", r.Header.Get("Authorization"))
}

func TestProviderAuthorizeWithoutKeySetsNothing(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "http://10.0.0.5", http.NoBody)
	require.NoError(t, ollama.New().Authorize(r, credentials.Source{}))
	require.Empty(t, r.Header)
}

func TestProviderAuthorizeConfigOverride(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "http://10.0.0.5", http.NoBody)
	err := ollama.New().Authorize(r, credentials.Source{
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
	fc, ok := ollama.New().(credentials.FormConnector)
	require.True(t, ok)
	ctx := context.Background()

	cred, params, err := fc.Submit(
		ctx,
		map[string]string{"baseUrl": "http://localhost:11434"},
		credentials.IntegrationConfig{},
	)
	require.NoError(t, err)
	require.Empty(t, cred.Data)
	require.Equal(t, credentials.Params{"baseUrl": "http://localhost:11434"}, params)

	_, _, err = fc.Submit(ctx, map[string]string{"apiKey": "k"}, credentials.IntegrationConfig{})
	require.Error(t, err)

	_, _, err = fc.Submit(
		ctx,
		map[string]string{"baseUrl": "nope"},
		credentials.IntegrationConfig{},
	)
	require.Error(t, err)
}

func TestProviderIDAndFields(t *testing.T) {
	p := ollama.New()
	require.Equal(t, credentials.ProviderID("ollama"), p.ID())
	fc, ok := p.(credentials.FormConnector)
	require.True(t, ok)
	fields := map[string]credentials.Field{}
	for _, f := range fc.Fields() {
		fields[f.Name] = f
	}
	require.True(t, fields["apiKey"].Optional)
	require.False(t, fields["baseUrl"].Optional)
}

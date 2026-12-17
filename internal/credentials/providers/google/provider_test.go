package google_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	"github.com/stretchr/testify/require"
)

func TestProviderHosts(t *testing.T) {
	got, err := google.New().Hosts(nil, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"generativelanguage.googleapis.com"}, got)

	_, err = google.New().Hosts(credentials.Params{"baseUrl": "https://x.example.com"}, nil)
	require.Error(t, err)
}

func TestProviderAuthorize(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://x.example.com", http.NoBody)
	err := google.New().Authorize(
		r,
		credentials.Source{Credential: credentials.Credential{Data: []byte("sk-1")}},
	)
	require.NoError(t, err)
	require.Equal(t, "sk-1", r.Header.Get("x-goog-api-key"))
}

func TestProviderAuthorizeConfigOverride(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://x.example.com", http.NoBody)
	err := google.New().Authorize(r, credentials.Source{
		Credential: credentials.Credential{Data: []byte("sk-1")},
		Integration: credentials.IntegrationConfig{
			Config: credentials.Params{"header": "X-Custom", "format": "Token %s"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "Token sk-1", r.Header.Get("X-Custom"))
	require.Empty(t, r.Header.Get("x-goog-api-key"))
}

func TestProviderSubmit(t *testing.T) {
	fc, ok := google.New().(credentials.FormConnector)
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

	_, _, err = fc.Submit(
		ctx,
		map[string]string{"apiKey": "k", "baseUrl": "https://p.example.com"},
		credentials.IntegrationConfig{},
	)
	require.Error(t, err)
}

func TestProviderIDAndFields(t *testing.T) {
	p := google.New()
	require.Equal(t, credentials.ProviderID("google.com"), p.ID())
	fc, ok := p.(credentials.FormConnector)
	require.True(t, ok)
	fields := map[string]credentials.Field{}
	for _, f := range fc.Fields() {
		fields[f.Name] = f
	}
	require.False(t, fields["apiKey"].Optional)
	require.NotContains(t, fields, "baseUrl")
}

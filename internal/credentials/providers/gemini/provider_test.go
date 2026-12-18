package gemini_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/gemini"
	"github.com/stretchr/testify/require"
)

func TestProviderHosts(t *testing.T) {
	got, err := gemini.New().Hosts(nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"generativelanguage.googleapis.com"}, got)

	_, err = gemini.New().Hosts(credentials.Params{"baseUrl": "https://x.example.com"})
	require.Error(t, err)
}

func TestProviderAuthorize(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://x.example.com", http.NoBody)
	err := gemini.New().Authorizer.Authorize(
		r,
		credentials.Source{Credential: credentials.Credential{Data: []byte("sk-1")}},
	)
	require.NoError(t, err)
	require.Equal(t, "sk-1", r.Header.Get("x-goog-api-key"))
}

func TestProviderAuthorizeConfigOverride(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://x.example.com", http.NoBody)
	err := gemini.New().Authorizer.Authorize(r, credentials.Source{
		Credential: credentials.Credential{Data: []byte("sk-1")},
		Params:     credentials.Params{"header": "X-Custom", "format": "Token %s"},
	})
	require.NoError(t, err)
	require.Equal(t, "Token sk-1", r.Header.Get("X-Custom"))
	require.Empty(t, r.Header.Get("x-goog-api-key"))
}

func TestProviderSubmit(t *testing.T) {
	fc := gemini.New().Form
	require.NotNil(t, fc)
	ctx := context.Background()

	_, _, err := fc.Submit(ctx, map[string]string{}, credentials.Client{})
	require.Error(t, err)

	cred, params, err := fc.Submit(
		ctx,
		map[string]string{"apiKey": "k"},
		credentials.Client{},
	)
	require.NoError(t, err)
	require.Equal(t, "k", string(cred.Data))
	require.Empty(t, params)

	_, _, err = fc.Submit(
		ctx,
		map[string]string{"apiKey": "k", "baseUrl": "https://p.example.com"},
		credentials.Client{},
	)
	require.Error(t, err)
}

func TestProviderIDAndFields(t *testing.T) {
	p := gemini.New()
	require.Equal(t, credentials.ProviderID("ai.google.dev"), p.ID)
	require.Equal(t, "Gemini", p.Name)
	fc := p.Form
	require.NotNil(t, fc)
	fields := map[string]credentials.Field{}
	for _, f := range fc.Fields() {
		fields[f.Name] = f
	}
	require.False(t, fields["apiKey"].Optional)
	require.NotContains(t, fields, "baseUrl")
}

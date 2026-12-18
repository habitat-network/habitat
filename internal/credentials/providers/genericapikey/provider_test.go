package genericapikey_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/genericapikey"
	"github.com/stretchr/testify/require"
)

func TestGenericAPIKeyHostValidation(t *testing.T) {
	p := genericapikey.New()
	require.Equal(t, credentials.ProviderID("generic-api-key"), p.ID)
	require.True(t, p.Private)
	fc := p.Form
	require.NotNil(t, fc)

	cases := []struct {
		host string
		ok   bool
	}{
		{"api.example.com", true},
		{"https://x", false},
		{"x/y", false},
		{"x:8443", false},
		{"*.x.com", false},
		{"10.0.0.1", false},
		{"::1", false},
		{"[::1]", false},
		{"", false},
		{"bad host", false},
	}
	for _, c := range cases {
		t.Run(c.host, func(t *testing.T) {
			cred, params, err := fc.Submit(context.Background(),
				map[string]string{"host": c.host, "apiKey": "k"}, credentials.IntegrationConfig{})
			if !c.ok {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, credentials.Params{"host": c.host}, params)
			rules, err := p.Hosts(params)
			require.NoError(t, err)
			require.Equal(t, []credentials.HostRule{"api.example.com"}, rules)

			r, _ := http.NewRequest(http.MethodGet, "https://api.example.com", http.NoBody)
			src := credentials.Source{Credential: cred, Params: params}
			require.NoError(t, p.Authorizer.Authorize(r, src))
			require.Equal(t, "Bearer k", r.Header.Get("Authorization"))
		})
	}

	_, err := p.Hosts(credentials.Params{"host": "*.x.com"})
	require.Error(t, err)
	_, err = p.Hosts(nil)
	require.Error(t, err)

	names := map[string]bool{}
	for _, f := range fc.Fields() {
		names[f.Name] = true
	}
	require.True(t, names["host"])
	require.True(t, names["apiKey"])
}

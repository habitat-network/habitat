package helpers_test

import (
	"context"
	"testing"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/stretchr/testify/require"
)

func TestBaseURLHosts(t *testing.T) {
	cases := []struct {
		name        string
		params      credentials.Params
		defaultHost string
		want        []credentials.HostRule
		fail        bool
	}{
		{
			name:        "default",
			defaultHost: "api.example.com",
			want:        []credentials.HostRule{"api.example.com"},
		},
		{name: "no url no default", fail: true},
		{
			name: "https", params: credentials.Params{"baseUrl": "https://proxy.example.com/v1"},
			want: []credentials.HostRule{"proxy.example.com"},
		},
		{
			name: "port dropped", params: credentials.Params{"baseUrl": "http://10.0.0.5:8080"},
			want: []credentials.HostRule{"10.0.0.5"},
		},
		{
			name: "ipv6", params: credentials.Params{"baseUrl": "http://[::1]:11434"},
			want: []credentials.HostRule{"::1", "[::1]"},
		},
		{name: "relative", params: credentials.Params{"baseUrl": "proxy.example.com"}, fail: true},
		{
			name:   "scheme",
			params: credentials.Params{"baseUrl": "ftp://proxy.example.com"},
			fail:   true,
		},
		{
			name:   "userinfo",
			params: credentials.Params{"baseUrl": "https://u:p@proxy.example.com"},
			fail:   true,
		},
		{name: "no host", params: credentials.Params{"baseUrl": "https://"}, fail: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := helpers.BaseURLHosts(c.params, c.defaultHost)
			if c.fail {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestBaseURLAPIKey(t *testing.T) {
	b := helpers.BaseURLAPIKey{DefaultHost: "api.example.com"}

	got, err := b.Hosts(nil, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"api.example.com"}, got)

	got, err = b.Hosts(credentials.Params{"baseUrl": "https://p.example.com"}, nil)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"p.example.com"}, got)

	var names []string
	for _, f := range b.Fields() {
		names = append(names, f.Name)
	}
	require.Equal(t, []string{"apiKey", "baseUrl"}, names)

	ctx := context.Background()
	cred, params, err := b.Submit(
		ctx,
		map[string]string{"apiKey": "k"},
		credentials.IntegrationConfig{},
	)
	require.NoError(t, err)
	require.Equal(t, "k", string(cred.Data))
	require.Empty(t, params)

	_, params, err = b.Submit(
		ctx,
		map[string]string{"apiKey": "k", "baseUrl": "https://p.example.com"},
		credentials.IntegrationConfig{},
	)
	require.NoError(t, err)
	require.Equal(t, credentials.Params{"baseUrl": "https://p.example.com"}, params)

	_, _, err = b.Submit(
		ctx,
		map[string]string{"apiKey": "k", "baseUrl": "nope"},
		credentials.IntegrationConfig{},
	)
	require.Error(t, err)
	_, _, err = b.Submit(
		ctx,
		map[string]string{"baseUrl": "https://p.example.com"},
		credentials.IntegrationConfig{},
	)
	require.Error(t, err)
}

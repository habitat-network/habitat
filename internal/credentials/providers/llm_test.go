package providers_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/anthropic"
	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	"github.com/habitat-network/habitat/internal/credentials/providers/ollama"
	"github.com/habitat-network/habitat/internal/credentials/providers/openai"
	"github.com/stretchr/testify/require"
)

func rules(rs ...string) []credentials.HostRule {
	out := make([]credentials.HostRule, len(rs))
	for i, r := range rs {
		out[i] = credentials.HostRule(r)
	}
	return out
}

func TestLLMProviderHosts(t *testing.T) {
	type tc struct {
		name   string
		p      credentials.Provider
		params credentials.Params
		want   []credentials.HostRule
		fail   bool
	}
	cases := []tc{
		{name: "openai default", p: openai.New(), want: rules("api.openai.com")},
		{
			name: "openai proxy", p: openai.New(),
			params: credentials.Params{"baseUrl": "https://proxy.example.com/v1"},
			want:   rules("proxy.example.com"),
		},
		{
			name: "openai port", p: openai.New(),
			params: credentials.Params{"baseUrl": "http://10.0.0.5:8080/v1"},
			want:   rules("10.0.0.5"),
		},
		{
			name: "openai relative", p: openai.New(),
			params: credentials.Params{"baseUrl": "proxy.example.com"}, fail: true,
		},
		{
			name: "openai scheme", p: openai.New(),
			params: credentials.Params{"baseUrl": "ftp://proxy.example.com"}, fail: true,
		},
		{
			name: "openai userinfo", p: openai.New(),
			params: credentials.Params{"baseUrl": "https://u:p@proxy.example.com"}, fail: true,
		},
		{name: "anthropic default", p: anthropic.New(), want: rules("api.anthropic.com")},
		{
			name: "anthropic proxy", p: anthropic.New(),
			params: credentials.Params{"baseUrl": "https://llm.example.com"},
			want:   rules("llm.example.com"),
		},
		{
			name: "google default", p: google.New(),
			want: rules("generativelanguage.googleapis.com"),
		},
		{
			name: "google base url", p: google.New(),
			params: credentials.Params{"baseUrl": "https://x.example.com"}, fail: true,
		},
		{name: "ollama missing url", p: ollama.New(), fail: true},
		{
			name: "ollama ip and port", p: ollama.New(),
			params: credentials.Params{"baseUrl": "http://10.0.0.5:11434"},
			want:   rules("10.0.0.5"),
		},
		{
			name: "ollama localhost", p: ollama.New(),
			params: credentials.Params{"baseUrl": "http://localhost:11434"},
			want:   rules("localhost"),
		},
		{
			name: "ollama ipv6", p: ollama.New(),
			params: credentials.Params{"baseUrl": "http://[::1]:11434"},
			want:   rules("::1", "[::1]"),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.p.Hosts(c.params, nil)
			if c.fail {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

// The rules match the host of a request URL as the store sees it.
func TestLLMProviderHostsMatchRequestHosts(t *testing.T) {
	for host, reqHosts := range map[string][]string{
		"http://10.0.0.5:11434":  {"10.0.0.5:11434", "10.0.0.5"},
		"http://[::1]:11434":     {"[::1]:11434", "[::1]"},
		"https://API.example.io": {"api.example.io", "api.example.io:443"},
	} {
		rs, err := ollama.New().Hosts(credentials.Params{"baseUrl": host}, nil)
		require.NoError(t, err)
		for _, h := range reqHosts {
			require.True(t, anyMatch(rs, h), "%s vs %s", host, h)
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

func TestLLMProviderAuthorize(t *testing.T) {
	cases := []struct {
		name         string
		p            credentials.Provider
		header, want string
	}{
		{"openai", openai.New(), "Authorization", "Bearer sk-1"},
		{"anthropic", anthropic.New(), "x-api-key", "sk-1"},
		{"google", google.New(), "x-goog-api-key", "sk-1"},
		{"ollama", ollama.New(), "Authorization", "Bearer sk-1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodGet, "https://x.example.com", http.NoBody)
			err := c.p.Authorize(
				r,
				credentials.Source{Credential: credentials.Credential{Data: []byte("sk-1")}},
			)
			require.NoError(t, err)
			require.Equal(t, c.want, r.Header.Get(c.header))
		})
	}

	t.Run("ollama without key sets nothing", func(t *testing.T) {
		r, _ := http.NewRequest(http.MethodGet, "http://10.0.0.5", http.NoBody)
		require.NoError(t, ollama.New().Authorize(r, credentials.Source{}))
		require.Empty(t, r.Header)
	})
}

func TestLLMProviderSubmit(t *testing.T) {
	ctx := context.Background()
	submit := func(p credentials.Provider, v map[string]string) (credentials.Credential, credentials.Params, error) {
		fc, ok := p.(credentials.FormConnector)
		require.True(t, ok)
		return fc.Submit(ctx, v, credentials.IntegrationConfig{})
	}

	for _, p := range []credentials.Provider{openai.New(), anthropic.New(), google.New()} {
		_, _, err := submit(p, map[string]string{})
		require.Error(t, err, p.ID())
		cred, params, err := submit(p, map[string]string{"apiKey": "k"})
		require.NoError(t, err, p.ID())
		require.Equal(t, "k", string(cred.Data))
		require.Empty(t, params)
	}

	for _, p := range []credentials.Provider{openai.New(), anthropic.New()} {
		_, params, err := submit(
			p,
			map[string]string{"apiKey": "k", "baseUrl": "https://p.example.com"},
		)
		require.NoError(t, err)
		require.Equal(t, credentials.Params{"baseUrl": "https://p.example.com"}, params)
		_, _, err = submit(p, map[string]string{"apiKey": "k", "baseUrl": "nope"})
		require.Error(t, err)
	}

	_, _, err := submit(
		google.New(),
		map[string]string{"apiKey": "k", "baseUrl": "https://p.example.com"},
	)
	require.Error(t, err)

	cred, params, err := submit(
		ollama.New(),
		map[string]string{"baseUrl": "http://localhost:11434"},
	)
	require.NoError(t, err)
	require.Empty(t, cred.Data)
	require.Equal(t, credentials.Params{"baseUrl": "http://localhost:11434"}, params)
	_, _, err = submit(ollama.New(), map[string]string{"apiKey": "k"})
	require.Error(t, err)
	_, _, err = submit(ollama.New(), map[string]string{"baseUrl": "nope"})
	require.Error(t, err)
}

func TestLLMProviderIDsAndFields(t *testing.T) {
	for id, p := range map[credentials.ProviderID]credentials.Provider{
		"openai": openai.New(), "anthropic": anthropic.New(),
		"google": google.New(), "ollama": ollama.New(),
	} {
		require.Equal(t, id, p.ID())
		fc, ok := p.(credentials.FormConnector)
		require.True(t, ok)
		names := map[string]bool{}
		for _, f := range fc.Fields() {
			names[f.Name] = true
		}
		require.True(t, names["apiKey"], id)
		for _, f := range fc.Fields() {
			switch f.Name {
			case "baseUrl":
				require.Equal(t, id != "ollama", f.Optional, id)
			case "apiKey":
				require.Equal(t, id == "ollama", f.Optional, id)
			}
		}
		require.Equal(t, id != "google", names["baseUrl"], id)
	}
}

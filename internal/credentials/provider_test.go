package credentials

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

type stubProvider struct{ id ProviderID }

func (s stubProvider) ID() ProviderID                         { return s.id }
func (stubProvider) Hosts(Params, Params) ([]HostRule, error) { return nil, nil }
func (stubProvider) Authorize(*http.Request, Source) error    { return nil }

func TestHostRuleMatches(t *testing.T) {
	tests := []struct {
		name string
		rule HostRule
		host string
		want bool
	}{
		{"exact", "api.example.com", "api.example.com", true},
		{"exact other host", "api.example.com", "other.example.com", false},
		{"wildcard one label", "*.example.com", "a.example.com", true},
		{"wildcard two labels", "*.example.com", "a.b.example.com", false},
		{"wildcard apex", "*.example.com", "example.com", false},
		{"wildcard suffix lookalike", "*.example.com", "evilexample.com", false},
		{"port stripped", "api.example.com", "api.example.com:443", true},
		{"wildcard port stripped", "*.example.com", "a.example.com:8443", true},
		{"case insensitive host", "api.example.com", "API.Example.COM", true},
		{"case insensitive rule", "API.example.com", "api.example.com", true},
		{"empty rule empty host", "", "", false},
		{"empty rule", "", "api.example.com", false},
		{"empty host", "api.example.com", "", false},
		{"bare wildcard", "*", "*", false},
		{"bare wildcard host", "*", "api.example.com", false},
		{"wildcard no suffix", "*.", "a.", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.rule.Matches(tt.host))
		})
	}
}

func TestRegistryRejectsDuplicate(t *testing.T) {
	_, err := NewRegistry(stubProvider{"a"}, stubProvider{"a"})
	require.Error(t, err)

	_, err = NewRegistry(stubProvider{""})
	require.Error(t, err)

	r, err := NewRegistry(stubProvider{"a"}, stubProvider{"b"})
	require.NoError(t, err)
	p, ok := r.Get("a")
	require.True(t, ok)
	require.Equal(t, ProviderID("a"), p.ID())
	_, ok = r.Get("missing")
	require.False(t, ok)
}

func TestRegistryRequestable(t *testing.T) {
	reg, err := NewRegistry(
		stubProvider{id: "openai.com"},
		stubProvider{id: "mcp"},
	)
	require.NoError(t, err)

	require.True(t, reg.Requestable("openai.com"), "registered domain")
	require.False(t, reg.Requestable("mcp"), "registered but not a domain")
	require.False(t, reg.Requestable("nosuch.example"), "unregistered domain")
}

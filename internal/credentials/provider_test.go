package credentials

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// stubConn is a connector and authorizer that does nothing.
type stubConn struct{}

func (stubConn) Authorize(*http.Request, Source) error { return nil }
func (stubConn) Fields() []Field                       { return nil }
func (stubConn) Submit(context.Context, map[string]string, Client) (
	Credential, Params, error,
) {
	return Credential{}, nil, nil
}
func (stubConn) Begin(context.Context, BeginInput) (string, []byte, error) { return "", nil, nil }
func (stubConn) Complete(context.Context, CompleteInput) (Credential, Params, error) {
	return Credential{}, nil, nil
}

// stub is a valid form provider with the given ID.
func stub(id ProviderID) Provider {
	return Provider{
		ID:         id,
		Hosts:      func(Params) ([]HostRule, error) { return []HostRule{"api.example.com"}, nil },
		Authorizer: stubConn{},
		Form:       stubConn{},
	}
}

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

func TestNewRegistryRejects(t *testing.T) {
	with := func(f func(*Provider)) Provider {
		p := stub("a.example")
		f(&p)
		return p
	}
	tests := []struct {
		name      string
		providers []Provider
	}{
		{"empty ID", []Provider{with(func(p *Provider) { p.ID = "" })}},
		{"duplicate ID", []Provider{stub("a.example"), stub("a.example")}},
		{"no authorizer", []Provider{with(func(p *Provider) { p.Authorizer = nil })}},
		{"no hosts", []Provider{with(func(p *Provider) { p.Hosts = nil })}},
		{"no connector", []Provider{with(func(p *Provider) { p.Form = nil })}},
		{"redirect without app", []Provider{with(func(p *Provider) { p.Redirect = stubConn{} })}},
		{"webhook account with no event account", []Provider{with(func(p *Provider) {
			p.WebhookAccount = func(Params) SourceAccountID { return "x" }
		})}},
		{"event account with no webhook account", []Provider{with(func(p *Provider) {
			p.WebhookEventAccount = func([]byte) SourceAccountID { return "x" }
		})}},
		{"mcp url host not covered", []Provider{with(func(p *Provider) {
			p.MCPURL = "https://mcp.example.com/mcp"
		})}},
		{"mcp url unparseable", []Provider{with(func(p *Provider) { p.MCPURL = "://" })}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewRegistry(tt.providers...)
			require.Error(t, err)
		})
	}
}

func TestNewRegistryAccepts(t *testing.T) {
	_, err := NewRegistry(
		stub("form.example"),
		Provider{
			ID: "redirect.example", App: "app",
			Hosts: func(Params) ([]HostRule, error) {
				return []HostRule{"api.example.com", "*.mcp.example.com"}, nil
			},
			MCPURL:     "https://x.mcp.example.com/mcp",
			Authorizer: stubConn{},
			Redirect:   stubConn{},
		},
		Provider{
			ID:      "private",
			Hosts:   func(Params) ([]HostRule, error) { return nil, nil },
			Private: true, Authorizer: stubConn{}, Redirect: stubConn{},
		},
	)
	require.NoError(t, err)
}

func TestRegistryGet(t *testing.T) {
	r, err := NewRegistry(stub("a.example"), stub("b.example"))
	require.NoError(t, err)
	p, ok := r.Get("a.example")
	require.True(t, ok)
	require.Equal(t, ProviderID("a.example"), p.ID)
	_, ok = r.Get("missing")
	require.False(t, ok)
}

func TestRegistryAllSorted(t *testing.T) {
	r, err := NewRegistry(stub("c.example"), stub("a.example"), stub("b.example"))
	require.NoError(t, err)
	var ids []ProviderID
	for _, p := range r.All() {
		ids = append(ids, p.ID)
	}
	require.Equal(t, []ProviderID{"a.example", "b.example", "c.example"}, ids)
}

func TestRequestableIsNotPrivate(t *testing.T) {
	mcp := stub("mcp")
	mcp.Private = true
	reg, err := NewRegistry(stub("openai.com"), mcp)
	require.NoError(t, err)

	require.True(t, reg.Requestable("openai.com"), "registered, not private")
	require.False(t, reg.Requestable("mcp"), "private")
	require.False(t, reg.Requestable("nosuch.example"), "unregistered")
}

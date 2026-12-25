package connections

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

// fakeCredentialProviders accepts exactly the providers it lists.
type fakeCredentialProviders map[credentials.ProviderID]bool

func (f fakeCredentialProviders) Requestable(id credentials.ProviderID) bool { return f[id] }

func TestValidateCredentialScopes(t *testing.T) {
	providers := fakeCredentialProviders{"openai.com": true}
	tests := []struct {
		name      string
		providers Providers
		requested []string
		wantErr   string
	}{
		{"proxy on a requestable provider", providers,
			[]string{"credential:openai.com?action=proxy"}, ""},
		{"non-credential scopes are ignored", providers,
			[]string{"atproto", "space:app.example.thing", "not a scope"}, ""},
		{"no scopes", providers, nil, ""},
		{"any provider", providers,
			[]string{"credential:*"}, "credential:*"},
		{"manage", providers,
			[]string{"credential:openai.com?action=manage"},
			"credential:openai.com?action=manage"},
		{"one connection", providers,
			[]string{"credential:openai.com?connection=c1"},
			"credential:openai.com?connection=c1"},
		{"unregistered provider", providers,
			[]string{"credential:nosuch.example"}, "credential:nosuch.example"},
		{"provider pear uses itself", providers,
			[]string{"credential:mcp"}, "credential:mcp"},
		{"malformed", providers,
			[]string{"credential:openai.com?action=bogus"},
			"credential:openai.com?action=bogus"},
		{"first offender is named", providers,
			[]string{"credential:openai.com?action=token", "credential:nosuch.example"},
			"credential:nosuch.example"},
		{"no registry", nil,
			[]string{"credential:openai.com?action=proxy"},
			"credential:openai.com?action=proxy"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCredentialScopes(tt.providers, tt.requested)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestWithheld(t *testing.T) {
	requested := []string{"atproto", "credential:openai.com?action=proxy", "credential:adp.com"}

	require.Equal(t, []string{"credential:openai.com?action=proxy", "credential:adp.com"},
		Withheld(requested, []string{"atproto"}))
	require.Equal(t, []string{"credential:adp.com"}, Withheld(requested, []string{
		"atproto", "credential:openai.com?action=proxy&connection=c1",
	}), "a narrowed scope still names its provider")
	require.Empty(t, Withheld(requested, requested))
}

func TestWithoutCredentials(t *testing.T) {
	requested := []string{"atproto", "credential:openai.com?action=proxy", "rpc:a"}

	require.Equal(t, []string{"atproto", "rpc:a"}, WithoutCredentials(requested))
	require.Len(t, requested, 3, "the list is not changed")
	require.Nil(t, WithoutCredentials(nil))
}

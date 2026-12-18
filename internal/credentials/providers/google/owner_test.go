package google

import (
	"net/url"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

// A product whose member scopes differ from its org scopes asks each owner
// for its own.
func TestGoogleBeginScopesByOwner(t *testing.T) {
	p := newProvider(product{
		id: "x.google.com", name: "X",
		orgScopes: []string{"org"}, memberScopes: []string{"member"},
		hosts: []credentials.HostRule{"x.googleapis.com"},
	}, Config{})
	for owner, want := range map[syntax.DID]string{"": "org", "did:plc:alice": "member"} {
		u, _, err := p.Redirect.Begin(t.Context(), credentials.BeginInput{
			State: "s", RedirectURI: "https://pear.example/cb", Member: owner,
			Client: credentials.Client{ID: "c"},
		})
		require.NoError(t, err)
		parsed, err := url.Parse(u)
		require.NoError(t, err)
		require.Equal(t, []string{"openid", "email", want},
			strings.Fields(parsed.Query().Get("scope")))
	}
}

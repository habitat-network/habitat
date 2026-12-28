package credential

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

func TestProxyHostPicksNamedOrFirst(t *testing.T) {
	hosts := []credentials.HostRule{"slack.com", "mcp.slack.com", "*.files.example"}
	for name, tc := range map[string]struct {
		asked string
		want  string
		ok    bool
	}{
		"default is the first":   {asked: "", want: "slack.com", ok: true},
		"a listed host":          {asked: "mcp.slack.com", want: "mcp.slack.com", ok: true},
		"an unlisted host":       {asked: "evil.example"},
		"a wildcard rule itself": {asked: "*.files.example"},
	} {
		got, ok := proxyHost(hosts, tc.asked)
		require.Equal(t, tc.ok, ok, name)
		require.Equal(t, tc.want, got, name)
	}
	_, ok := proxyHost([]credentials.HostRule{"*.example"}, "")
	require.False(t, ok, "a wildcard first host names no default")
}

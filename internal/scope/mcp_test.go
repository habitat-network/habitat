package scope

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsMCP(t *testing.T) {
	for _, raw := range []string{"mcp", "mcp_tool:github", "mcp_res:x", "mcp_prompt:x"} {
		require.True(t, IsMCP(raw), raw)
	}
	for _, raw := range []string{"", "atproto", "mcpx", "mcp:", "mcp_tool"} {
		require.False(t, IsMCP(raw), raw)
	}
}

func TestHasMCP(t *testing.T) {
	require.True(t, HasMCP([]string{"atproto", "mcp_tool:github"}))
	require.False(t, HasMCP([]string{"atproto", "space:*"}))
	require.False(t, HasMCP(nil))
}

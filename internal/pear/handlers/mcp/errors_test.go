package mcp_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	mcphandler "github.com/habitat-network/habitat/internal/pear/handlers/mcp"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

// Connecting and disconnecting servers is covered in mcp_test.go.
func TestServer_McpDisconnectServer(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	t.Run("requires an id", func(t *testing.T) {
		var out struct{}
		code := client.Procedure(
			ts.Handler(mcphandler.DisconnectServer),
			habitat.NetworkHabitatMcpDisconnectServerInput{Org: orgDID},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_HandlerValidationErrors(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)

	t.Run("mcp update requires an id", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var out struct{}
		code := client.Procedure(
			ts.Handler(mcphandler.UpdateServer),
			habitat.NetworkHabitatMcpUpdateServerInput{Org: orgDID},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("mcp remove requires an id", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var out struct{}
		code := client.Procedure(
			ts.Handler(mcphandler.RemoveServer),
			habitat.NetworkHabitatMcpRemoveServerInput{Org: orgDID},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

}

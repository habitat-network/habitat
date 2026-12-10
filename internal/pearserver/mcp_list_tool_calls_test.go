package pearserver_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/mcpaudit"
)

func TestServer_ListToolCalls(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := newTestServer(t, admin)
	orgDID := newTestGroup(t, ts, "acme", admin)
	admitToGroup(t, ts, orgDID, alice)
	org := syntax.DID(orgDID)

	audit := mcpaudit.NewStore(ts.DB)
	for _, c := range []mcpaudit.ToolCall{
		{Org: org, Actor: alice, Tool: "alices", ClientID: "https://client.example", ClientName: "claude-ai", ClientVersion: "1.0"},
		{Org: org, Actor: bob, Tool: "bobs", Server: "github", ServerTool: "search", Outcome: mcpaudit.OutcomeToolError, Error: "rate limited"},
		{Org: "did:plc:elsewhere", Actor: alice, Tool: "elsewhere"},
	} {
		c.CalledAt = time.Now()
		if c.Outcome == "" {
			c.Outcome = mcpaudit.OutcomeOK
		}
		require.NoError(t, audit.Record(t.Context(), c))
	}

	list := func(
		t *testing.T, caller syntax.DID, params url.Values,
	) (int, habitat.NetworkHabitatMcpListToolCallsOutput) {
		t.Helper()
		as := newTestServerAs(t, ts, caller, authn.ValidatorMethodServiceAuth)
		var out habitat.NetworkHabitatMcpListToolCallsOutput
		code := client.Query(as.Server.ListToolCalls, params, &out)
		return code, out
	}
	tools := func(out habitat.NetworkHabitatMcpListToolCallsOutput) []string {
		var names []string
		for _, c := range out.Calls {
			names = append(names, c.Tool)
		}
		return names
	}

	t.Run("an admin sees every member's calls", func(t *testing.T) {
		code, out := list(t, admin, url.Values{"org": {orgDID}})
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{"bobs", "alices"}, tools(out))
		bobs := out.Calls[0]
		require.Equal(t, bob.String(), bobs.Actor)
		require.Equal(t, "github", bobs.Server)
		require.Equal(t, "search", bobs.ServerTool)
		require.Equal(t, "toolError", bobs.Outcome)
		require.Equal(t, "rate limited", bobs.Error)
		alices := out.Calls[1]
		require.Equal(t, "https://client.example", alices.Client.ClientId)
		require.Equal(t, "claude-ai", alices.Client.ImplementationName)
		require.Equal(t, "1.0", alices.Client.ImplementationVersion)
	})

	t.Run("an admin filters by member", func(t *testing.T) {
		code, out := list(t, admin, url.Values{"org": {orgDID}, "actor": {bob.String()}})
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{"bobs"}, tools(out))
	})

	t.Run("a member sees only their own calls", func(t *testing.T) {
		code, out := list(t, alice, url.Values{"org": {orgDID}})
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{"alices"}, tools(out))
	})

	t.Run("a member can't list another member's calls", func(t *testing.T) {
		code, _ := list(t, alice, url.Values{"org": {orgDID}, "actor": {bob.String()}})
		require.Equal(t, http.StatusUnauthorized, code)
	})

	t.Run("a non-member can't list", func(t *testing.T) {
		code, _ := list(t, bob, url.Values{"org": {orgDID}})
		require.Equal(t, http.StatusUnauthorized, code)
	})

	t.Run("pages", func(t *testing.T) {
		code, out := list(t, admin, url.Values{"org": {orgDID}, "limit": {"1"}})
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{"bobs"}, tools(out))
		require.NotEmpty(t, out.Cursor)
		code, out = list(
			t,
			admin,
			url.Values{"org": {orgDID}, "limit": {"1"}, "cursor": {out.Cursor}},
		)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{"alices"}, tools(out))
		require.Empty(t, out.Cursor)
	})

	t.Run("rejects a bad limit or cursor", func(t *testing.T) {
		code, _ := list(t, admin, url.Values{"org": {orgDID}, "limit": {"500"}})
		require.Equal(t, http.StatusBadRequest, code)
		code, _ = list(t, admin, url.Values{"org": {orgDID}, "cursor": {"x"}})
		require.Equal(t, http.StatusBadRequest, code)
	})
}

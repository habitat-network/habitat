package mcpserver

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/mcpaudit"
)

// fakeAuditLog keeps the entries it is asked to record.
type fakeAuditLog struct {
	mu    sync.Mutex
	calls []mcpaudit.ToolCall
}

func (f *fakeAuditLog) Record(_ context.Context, call mcpaudit.ToolCall) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	return nil
}

func (f *fakeAuditLog) recorded() []mcpaudit.ToolCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mcpaudit.ToolCall(nil), f.calls...)
}

func TestAuditLogRecordsToolCalls(t *testing.T) {
	ctx := t.Context()
	spacesStore, permStore := setupStores(t)
	member := syntax.DID("did:plc:member")

	downstream := newFakeMCPServer(t)
	connected := newFakeConnectedServers()
	connected.connect(member, testOrg, "fake", downstream.URL, nil)

	const clientID authn.ClientID = "https://client.example/metadata.json"
	session := boundSession(member, testOrg, "mcp_tool:*", "mcp_res:*", "mcp_prompt:*")
	session.ClientID = clientID
	group := groupSession(testOrg, member, "mcp_tool:*")
	group.ClientID = clientID
	tokens := fakeTokens{sessions: map[string]authn.MCPSession{
		"member-token": session, "group-token": group,
	}}

	log := &fakeAuditLog{}
	srv := New(
		tokens,
		spacesStore,
		enforcerFor(t, spacesStore, permStore),
		connected,
		nil,
		newTestDirectory(),
		"https://habitat.example",
		"https://habitat.example/mcp",
		WithAuditLog(log),
	)
	httpServer := httptest.NewServer(srv.Handler())
	defer httpServer.Close()

	client, err := connectAs(t, ctx, httpServer.URL, "member-token")
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	call := func(name string, args map[string]any) {
		t.Helper()
		_, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err)
	}
	call("fake:ping", map[string]any{})
	call("call_tool", map[string]any{"name": "fake:echo", "arguments": map[string]any{"text": ""}})
	call("get_record", map[string]any{"uri": "not-a-uri"})

	calls := log.recorded()
	require.Len(t, calls, 3)
	for _, c := range calls {
		require.Equal(t, testOrg, c.Org)
		require.Equal(t, member, c.Actor)
		require.Empty(t, c.Authorizer)
		require.Equal(t, clientID, c.ClientID)
		require.Equal(t, "test-client", c.ClientName)
		require.Equal(t, "0.0.1", c.ClientVersion)
		require.Equal(t, client.ID(), c.SessionID)
		require.False(t, c.CalledAt.IsZero())
	}

	ping := calls[0]
	require.Equal(t, "fake:ping", ping.Tool)
	require.Equal(t, "fake", ping.Server)
	require.Equal(t, "ping", ping.ServerTool)
	require.Equal(t, mcpaudit.OutcomeOK, ping.Outcome)
	require.Positive(t, ping.ResultBytes)

	echo := calls[1]
	require.Equal(t, "call_tool", echo.Tool)
	require.Equal(t, "fake", echo.Server)
	require.Equal(t, "echo", echo.ServerTool)
	require.JSONEq(t, `{"name":"fake:echo","arguments":{"text":""}}`, echo.Arguments)
	require.Equal(t, mcpaudit.OutcomeToolError, echo.Outcome)
	require.Equal(t, "nothing to echo", echo.Error)

	record := calls[2]
	require.Equal(t, "get_record", record.Tool)
	require.Empty(t, record.Server)
	require.Equal(t, mcpaudit.OutcomeToolError, record.Outcome)
	require.Contains(t, record.Error, "invalid uri")

	t.Run("a group session records the group and its authorizer", func(t *testing.T) {
		groupClient, err := connectAs(t, ctx, httpServer.URL, "group-token")
		require.NoError(t, err)
		defer func() { _ = groupClient.Close() }()
		_, err = groupClient.CallTool(ctx, &mcp.CallToolParams{Name: "fake:ping"})
		require.NoError(t, err)
		calls := log.recorded()
		last := calls[len(calls)-1]
		require.Equal(t, testOrg, last.Actor)
		require.Equal(t, member.String(), last.Authorizer)
		require.Equal(t, clientID, last.ClientID)
	})
}

func TestAuditLogRecordsUnknownTool(t *testing.T) {
	ctx := t.Context()
	spacesStore, permStore := setupStores(t)
	log := &fakeAuditLog{}
	srv := New(
		fakeTokens{},
		spacesStore,
		enforcerFor(t, spacesStore, permStore),
		newFakeConnectedServers(),
		nil,
		newTestDirectory(),
		"https://habitat.example",
		"https://habitat.example/mcp",
		WithAuditLog(log),
	)
	httpServer := httptest.NewServer(srv.Handler())
	defer httpServer.Close()

	session, err := connectAs(t, ctx, httpServer.URL, "did:plc:member")
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "nope:missing"})
	require.Error(t, err)

	calls := log.recorded()
	require.Len(t, calls, 1)
	require.Equal(t, "nope:missing", calls[0].Tool)
	require.Equal(t, mcpaudit.OutcomeError, calls[0].Outcome)
	require.NotEmpty(t, calls[0].Error)
}

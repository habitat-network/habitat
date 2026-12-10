package mcpaudit_test

import (
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/mcpaudit"
)

const (
	org   = syntax.DID("did:plc:org")
	other = syntax.DID("did:plc:other")
	alice = syntax.DID("did:plc:alice")
	bob   = syntax.DID("did:plc:bob")
	group = syntax.DID("did:plc:group")
)

func newStore(t *testing.T) *mcpaudit.Store {
	t.Helper()
	return mcpaudit.NewStore(db_testutil.NewDB(t, mcpaudit.Models()))
}

func record(t *testing.T, s *mcpaudit.Store, call mcpaudit.ToolCall) {
	t.Helper()
	if call.CalledAt.IsZero() {
		call.CalledAt = time.Now()
	}
	if call.Outcome == "" {
		call.Outcome = mcpaudit.OutcomeOK
	}
	require.NoError(t, s.Record(t.Context(), call))
}

func tools(page mcpaudit.Page) []string {
	out := make([]string, len(page.Calls))
	for i, c := range page.Calls {
		out[i] = c.Tool
	}
	return out
}

func TestListNewestFirstPaged(t *testing.T) {
	s := newStore(t)
	for _, tool := range []string{"a", "b", "c"} {
		record(t, s, mcpaudit.ToolCall{Org: org, Actor: alice, Tool: tool})
	}
	record(t, s, mcpaudit.ToolCall{Org: other, Actor: alice, Tool: "elsewhere"})

	page, err := s.List(t.Context(), mcpaudit.ListParams{Org: org, Limit: 2})
	require.NoError(t, err)
	require.Equal(t, []string{"c", "b"}, tools(page))
	require.NotEmpty(t, page.NextCursor)

	page, err = s.List(
		t.Context(),
		mcpaudit.ListParams{Org: org, Limit: 2, Cursor: page.NextCursor},
	)
	require.NoError(t, err)
	require.Equal(t, []string{"a"}, tools(page))
	require.Empty(t, page.NextCursor)
}

func TestListByActorIncludesAuthorizedCalls(t *testing.T) {
	s := newStore(t)
	record(t, s, mcpaudit.ToolCall{Org: org, Actor: alice, Tool: "mine"})
	record(t, s, mcpaudit.ToolCall{Org: org, Actor: bob, Tool: "bobs"})
	record(
		t,
		s,
		mcpaudit.ToolCall{Org: org, Actor: group, Authorizer: alice.String(), Tool: "authorized"},
	)

	page, err := s.List(t.Context(), mcpaudit.ListParams{Org: org, Actor: alice})
	require.NoError(t, err)
	require.Equal(t, []string{"authorized", "mine"}, tools(page))
}

func TestRecordTruncates(t *testing.T) {
	s := newStore(t)
	record(t, s, mcpaudit.ToolCall{
		Org: org, Actor: alice, Tool: "big",
		Arguments: strings.Repeat("x", mcpaudit.MaxArgumentsBytes+1),
		Error:     strings.Repeat("e", mcpaudit.MaxErrorBytes+1),
	})
	page, err := s.List(t.Context(), mcpaudit.ListParams{Org: org})
	require.NoError(t, err)
	require.Len(t, page.Calls, 1)
	require.Len(t, page.Calls[0].Arguments, mcpaudit.MaxArgumentsBytes)
	require.True(t, page.Calls[0].ArgumentsTruncated)
	require.Len(t, page.Calls[0].Error, mcpaudit.MaxErrorBytes)
}

func TestListRejectsBadCursor(t *testing.T) {
	s := newStore(t)
	_, err := s.List(t.Context(), mcpaudit.ListParams{Org: org, Cursor: "nope"})
	require.ErrorIs(t, err, mcpaudit.ErrInvalidCursor)
}

package oauthserver

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScopesStrategy(t *testing.T) {
	t.Run("wildcard satisfies single", func(t *testing.T) {
		require.True(t, scopeStrategy(
			[]string{"space:*?action=read"}, "space:com.example.type?action=read"))
	})
	t.Run("missing scope", func(t *testing.T) {
		require.False(t, scopeStrategy(
			[]string{"space:com.example.otherType?action=read"},
			"space:com.example.type?action=read"))
	})
	t.Run("empty granted not satisfied", func(t *testing.T) {
		require.False(t, scopeStrategy([]string{}, "space:com.example.type?action=read"))
	})
	t.Run("missing action", func(t *testing.T) {
		require.False(t, scopeStrategy(
			[]string{"space:com.example.type?action=read"},
			"space:com.example.type?action=read&action=create"))
	})
	t.Run("org scopes are no longer understood", func(t *testing.T) {
		require.False(t, scopeStrategy([]string{"org:*"}, "org:com.example.type"))
	})
	t.Run("unsupported scopes match exactly", func(t *testing.T) {
		require.True(t, scopeStrategy([]string{"atproto"}, "atproto"))
		require.False(t, scopeStrategy([]string{"transition:generic"}, "atproto"))
	})
	t.Run("needle covered across a multi-item haystack", func(t *testing.T) {
		require.True(t, scopeStrategy(
			[]string{"space:com.example.type?action=read", "space:com.example.type?action=create"},
			"space:com.example.type?action=read&action=create",
		))
	})
}

func TestScopeStrategySpaceScopes(t *testing.T) {
	client := []string{
		"atproto",
		"transition:generic",
		"space:*?authority=*&action=read",
		"space:*?authority=*&collection=*&manage=create&manage=update&manage=delete",
	}
	require.True(t, scopeStrategy(client,
		"space:*?action=create&collection=%2A&manage=create&manage=update&manage=delete"))
	require.True(t, scopeStrategy(client,
		"space:org.atgrp.inbox?action=read_self&authority=%2A&skey=self"))
	require.False(t, scopeStrategy(client[:3], "space:*?action=create&collection=%2A"))
	require.False(t, scopeStrategy(client, "space:not an nsid"))
}

// A member's sign-in asks for less than the client registers: reads, plus
// writes to a few named collections, and creating spaces only.
func TestScopeStrategyMemberScopeWithinRegistered(t *testing.T) {
	registered := []string{
		"atproto",
		"space:*?authority=*&action=read",
		"space:*?authority=*&collection=org.atgrp.confirmation&collection=network.habitat.docs.comment&action=create&action=update&action=delete&manage=create",
		"space:*?authority=*&collection=*&manage=create&manage=update&manage=delete",
	}
	member := []string{
		"atproto",
		"space:*?authority=*&action=read",
		"space:*?authority=*&collection=org.atgrp.confirmation&collection=network.habitat.docs.comment&action=create&action=update&action=delete&manage=create",
	}
	for _, scope := range member {
		require.True(t, scopeStrategy(registered, scope), scope)
	}
	// The member scope alone does not grant managing (updating or deleting) spaces.
	require.False(t, scopeStrategy(member,
		"space:*?action=create&collection=%2A&manage=create&manage=update&manage=delete"))
}

func TestScopeStrategyMCPScopes(t *testing.T) {
	client := []string{"mcp", "mcp_tool:*", "mcp_res:*", "mcp_prompt:*"}
	for _, scope := range []string{
		"mcp", "mcp_tool:*", "mcp_tool:slack?tools=a", "mcp_tool:slack?tools=*",
		"mcp_res:slack", "mcp_prompt:slack",
	} {
		require.True(t, scopeStrategy(client, scope), scope)
	}
	require.True(t, scopeStrategy([]string{"mcp_tool:slack?tools=a"}, "mcp_tool:slack?tools=a"))
	require.False(t, scopeStrategy([]string{"mcp_tool:*"}, "mcp_res:slack"))
	require.False(t, scopeStrategy([]string{"mcp_res:*"}, "mcp_tool:slack?tools=a"))
	require.False(t, scopeStrategy([]string{"mcp_tool:other?tools=*"}, "mcp_tool:slack?tools=a"))
	require.False(t, scopeStrategy(client, "mcp_tool:bad name"))
	require.False(t, scopeStrategy([]string{"mcp"}, "mcp_tool:slack?tools=a"))
}

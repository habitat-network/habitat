package oauthserver

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScopesStrategy(t *testing.T) {
	t.Run("wildcard satisfies single", func(t *testing.T) {
		ok := scopeStrategy([]string{"org:*"}, "org:com.example.type")
		require.True(t, ok)
	})
	t.Run("exact match", func(t *testing.T) {
		ok := scopeStrategy([]string{"org:com.example.type"}, "org:com.example.type")
		require.True(t, ok)
	})
	t.Run("missing scope", func(t *testing.T) {
		ok := scopeStrategy([]string{"org:com.example.otherType"}, "org:com.example.type")
		require.False(t, ok)
	})
	t.Run("empty granted not satisfied", func(t *testing.T) {
		ok := scopeStrategy([]string{}, "org:com.example.type")
		require.False(t, ok)
	})
	t.Run("actionless grant covers an action", func(t *testing.T) {
		require.True(t, scopeStrategy(
			[]string{"org:com.example.type"}, "org:com.example.type?action=create"))
	})
	t.Run("missing action", func(t *testing.T) {
		require.False(t, scopeStrategy(
			[]string{"org:com.example.type?action=create"}, "org:com.example.type?action=update"))
	})
	t.Run("org grants no space access", func(t *testing.T) {
		require.False(t, scopeStrategy([]string{"org:*"}, "space:*?action=read"))
	})
	t.Run("unsupported scopes match exactly", func(t *testing.T) {
		require.True(t, scopeStrategy([]string{"atproto"}, "atproto"))
		require.False(t, scopeStrategy([]string{"transition:generic"}, "atproto"))
	})
	t.Run("needle in multi-item haystack", func(t *testing.T) {
		ok := scopeStrategy(
			[]string{"org:com.example.otherType", "org:com.example.type"},
			"org:com.example.type",
		)
		require.True(t, ok)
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

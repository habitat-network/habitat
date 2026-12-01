package oauthserver

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPermissionFromScope(t *testing.T) {
	tests := []struct {
		name    string
		scope   string
		want    permission
		wantErr bool
	}{
		{
			name:  "all spaces types wildcard",
			scope: "org:*",
			want:  permission{Resource: "org"},
		},
		{
			name:  "single space type",
			scope: "org:com.example.type",
			want:  permission{Resource: "org", Namespace: "com.example.type"},
		},
		{
			name:  "single space with actions",
			scope: "org:com.example.type?action=create&action=update",
			want: permission{
				Resource:  "org",
				Namespace: "com.example.type",
				Actions:   []scopeAction{ActionCreate, ActionUpdate},
			},
		},
		{
			name:    "unknown resource",
			scope:   "invalid:*",
			wantErr: true,
		},
		{
			name:    "empty scope",
			scope:   "",
			wantErr: true,
		},
		{
			name:    "no positional value",
			scope:   "org",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := permissionFromScope(tt.scope)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestScopeMatch(t *testing.T) {
	tests := []struct {
		name     string
		granted  permission
		required permission
		want     bool
	}{
		{
			name:     "wildcard matches any space type",
			granted:  permission{Resource: "org"},
			required: permission{Resource: "org", Namespace: "com.example.type"},
			want:     true,
		},
		{
			name:     "exact match",
			granted:  permission{Resource: "org", Namespace: "com.example.type"},
			required: permission{Resource: "org", Namespace: "com.example.type"},
			want:     true,
		},
		{
			name:     "different collection no match",
			granted:  permission{Resource: "org", Namespace: "com.example.type"},
			required: permission{Resource: "org", Namespace: "com.example.like"},
			want:     false,
		},
		{
			name:    "wildcard matches with action constraint",
			granted: permission{Resource: "org"},
			required: permission{
				Resource:  "org",
				Namespace: "com.example.type",
				Actions:   []scopeAction{ActionCreate},
			},
			want: true,
		},
		{
			name: "granted nil actions satisfies any action requirement",
			granted: permission{
				Resource:  "org",
				Namespace: "com.example.type",
			},
			required: permission{
				Resource:  "org",
				Namespace: "com.example.type",
				Actions:   []scopeAction{ActionCreate},
			},
			want: true,
		},
		{
			name: "granted specific action satisfies actionless required",
			granted: permission{
				Resource:  "org",
				Namespace: "com.example.type",
				Actions:   []scopeAction{ActionCreate},
			},
			required: permission{
				Resource:  "org",
				Namespace: "com.example.type",
			},
			want: true,
		},
		{
			name: "missing action in granted fails",
			granted: permission{
				Resource:  "org",
				Namespace: "com.example.type",
				Actions:   []scopeAction{ActionCreate},
			},
			required: permission{
				Resource:  "org",
				Namespace: "com.example.type",
				Actions:   []scopeAction{ActionUpdate},
			},
			want: false,
		},
		{
			name:     "different resource no match",
			granted:  permission{Resource: "repo", Namespace: "com.example.type"},
			required: permission{Resource: "org", Namespace: "com.example.type"},
			want:     false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := scopeMatch(tt.granted, tt.required)
			require.Equal(t, tt.want, got)
		})
	}
}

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

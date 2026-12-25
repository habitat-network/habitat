package scope

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScopeDescribe(t *testing.T) {
	descs, spaceTypes := Describe([]string{
		"atproto",
		"include:network.habitat.authGroup",
		"include:com.example.unknownSet",
		"space:org.atgrp.meta?authority=*&action=read",
		"rpc:org.atgrp.leaveGroup?aud=*",
		"not a scope",
		"mcp",
	})
	require.Len(t, descs, 7)

	require.Equal(t, "atproto", descs[0].Resource)

	set := descs[1]
	require.Equal(t, "include", set.Resource)
	require.Equal(t, "network.habitat.authGroup", set.NSID)
	require.Equal(t, "Habitat group", set.Title)
	require.NotEmpty(t, set.Detail)
	require.NotEmpty(t, set.Permissions)
	require.Equal(t, "rpc", set.Permissions[0].Resource)
	require.Contains(t, set.Permissions[0].Endpoint, "network.habitat.mcp.listServers")

	unknown := descs[2]
	require.Equal(t, "include", unknown.Resource)
	require.Equal(t, "com.example.unknownSet", unknown.NSID)
	require.Empty(t, unknown.Title)
	require.Empty(t, unknown.Permissions)

	space := descs[3]
	require.Equal(t, "space", space.Resource)
	require.Len(t, space.Permissions, 1)
	require.Equal(t, "org.atgrp.meta", space.Permissions[0].SpaceType)
	require.Equal(t, []string{"read"}, space.Permissions[0].Action)

	require.Equal(t, "rpc", descs[4].Resource)
	require.Equal(t, []string{"org.atgrp.leaveGroup"}, descs[4].Permissions[0].Endpoint)

	require.Empty(t, descs[5].Resource)

	require.Equal(t, "mcp", descs[6].Resource)

	require.Equal(t, "Document", spaceTypes["network.habitat.docs"].Title)
	require.Contains(t, spaceTypes["network.habitat.docs"].Collections, "network.habitat.docs.crdt")
	require.Equal(t, "Group info", spaceTypes["org.atgrp.meta"].Title)
}

func TestScopeDescribeCredential(t *testing.T) {
	descs, _ := Describe([]string{"credential:github.com?action=proxy&action=token"})
	require.Len(t, descs, 1)
	require.Equal(t, "credential", descs[0].Resource)
	require.Equal(t, "github.com", descs[0].Title)
	require.Equal(t, []string{"proxy", "token"}, descs[0].Credential.Actions)
	require.Empty(t, descs[0].Credential.Connections)
}

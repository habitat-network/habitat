package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
)

func TestStoreAllowsMethod(t *testing.T) {
	p, store, _ := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	plain := syntax.DID("did:plc:plain")
	_, err = store.CreateMembership(ctx, group, plain, []string{MemberRole})
	require.NoError(t, err)

	for _, tc := range []struct {
		name   string
		actor  syntax.DID
		method syntax.NSID
		want   bool
	}{
		{"an admin configures LLM connections", creator, "network.habitat.llm.addConnection", true},
		{"an admin configures MCP servers", creator, "network.habitat.mcp.addServer", true},
		{"an admin holds no unrelated method", creator, "com.example.unrelated", false},
		{"a plain member configures nothing", plain, "network.habitat.llm.addConnection", false},
		{"a non-member configures nothing", "did:plc:stranger", "network.habitat.mcp.addServer", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed, err := store.AllowsMethod(ctx, group, tc.actor, tc.method)
			require.NoError(t, err)
			require.Equal(t, tc.want, allowed)
		})
	}
}

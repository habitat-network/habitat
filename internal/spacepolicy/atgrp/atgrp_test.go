package atgrp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	group  = syntax.DID("did:plc:group")
	admin  = syntax.DID("did:plc:admin")
	member = syntax.DID("did:plc:member")
	viewer = syntax.DID("did:plc:viewer")
)

var space = habitat_syntax.ConstructSpaceURI(group, "com.example.forum", "general")

type fakeRoles map[syntax.DID][]atgrp.RoleID

func (f fakeRoles) MemberRoles(
	_ context.Context,
	g, m syntax.DID,
) ([]atgrp.RoleID, error) {
	if g != group {
		return nil, fmt.Errorf("unexpected group %s", g)
	}
	return f[m], nil
}

var roles = fakeRoles{
	admin:  {"admin", "member"},
	member: {"member"},
	viewer: {"viewer"},
}

func TestParse(t *testing.T) {
	const valid = `{
		"$type":"org.atgrp.policy","publicRead":true,"unlisted":true,
		"grants":[{"role":"member","read":true,"write":true,"permissions":["space:*?manage=delete"]}]
	}`
	cfg, err := atgrp.New(roles).Parse(json.RawMessage(valid))
	require.NoError(t, err)
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	// Only the policy carries a $type: it is an open union member.
	require.JSONEq(t, `{
		"$type":"org.atgrp.policy","publicRead":true,"unlisted":true,
		"grants":[{"role":"member","read":true,"write":true,
			"permissions":["space:*?manage=delete"]}]
	}`, string(raw))

	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf(`{"role":"r%d"}`, i)
	}
	for name, raw := range map[string]string{
		"missing grants":   `{"$type":"org.atgrp.policy"}`,
		"too many grants":  `{"$type":"org.atgrp.policy","grants":[` + strings.Join(tooMany, ",") + `]}`,
		"duplicate role":   `{"$type":"org.atgrp.policy","grants":[{"role":"a"},{"role":"a"}]}`,
		"invalid role":     `{"$type":"org.atgrp.policy","grants":[{"role":"a/b"}]}`,
		"empty permission": `{"$type":"org.atgrp.policy","grants":[{"role":"a","permissions":[""]}]}`,
		"bad json":         `[1]`,
	} {
		_, err := atgrp.New(roles).Parse(json.RawMessage(raw))
		require.ErrorIs(t, err, spacepolicy.ErrInvalidPolicy, name)
	}
}

func TestMarshalAlwaysHasGrants(t *testing.T) {
	raw, err := json.Marshal(atgrp.Config{})
	require.NoError(t, err)
	require.JSONEq(t, `{"$type":"org.atgrp.policy","grants":[]}`, string(raw))
}

func TestCheck(t *testing.T) {
	const (
		private = `{"$type":"org.atgrp.policy","grants":[
			{"role":"member","read":true},{"role":"admin","read":true,"write":true}]}`
		public = `{"$type":"org.atgrp.policy","publicRead":true,"grants":[
			{"role":"member","read":true,"write":true}]}`
	)
	user := func(did syntax.DID) spacepolicy.Actor { return spacepolicy.UserActor{DID: did} }
	tests := []struct {
		name   string
		policy string
		actor  spacepolicy.Actor
		action spacepolicy.Action
		want   bool
	}{
		{"role with read reads", private, user(member), spacepolicy.ActionRead, true},
		{"role without write can't write", private, user(member), spacepolicy.ActionWrite, false},
		{"grants union across roles", private, user(admin), spacepolicy.ActionWrite, true},
		{"role without a grant can't read", private, user(viewer), spacepolicy.ActionRead, false},
		{"non-member can't read", private, user("did:plc:x"), spacepolicy.ActionRead, false},
		{
			"anonymous can't read",
			private,
			spacepolicy.AnonymousActor{},
			spacepolicy.ActionRead,
			false,
		},
		{"members don't manage", private, user(admin), spacepolicy.ActionManage, false},
		{"publicRead lets anyone read", public, spacepolicy.AnonymousActor{},
			spacepolicy.ActionRead, true},
		{"publicRead doesn't let non-members write", public, user("did:plc:x"),
			spacepolicy.ActionWrite, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := atgrp.New(roles).Parse(json.RawMessage(tt.policy))
			require.NoError(t, err)
			got, err := cfg.Check(t.Context(), spacepolicy.Request{
				Space: space, Actor: tt.actor, Action: tt.action,
			})
			require.NoError(t, err)
			require.Equal(t, tt.want, got.Allowed)
		})
	}
}

func TestType(t *testing.T) {
	p := atgrp.New(roles)
	require.Equal(t, atgrp.Type, p.Type())
	cfg, err := p.Parse(json.RawMessage(`{"$type":"org.atgrp.policy","grants":[]}`))
	require.NoError(t, err)
	require.Equal(t, atgrp.Type, cfg.Type())
}

func TestReadersFollowsPublicRead(t *testing.T) {
	for _, public := range []bool{true, false} {
		cfg := atgrp.Config{Lexicon: atgrp_api.Policy{PublicRead: opt.NonZero(public)}}
		got, err := cfg.Readers(t.Context(), space)
		require.NoError(t, err)
		require.Equal(t, spacepolicy.Audience{Public: public}, got)
	}
}

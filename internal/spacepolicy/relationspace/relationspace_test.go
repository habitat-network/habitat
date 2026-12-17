package relationspace_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var space = habitat_syntax.ConstructSpaceURI("did:plc:owner", "com.example.docs", "self")

// fakeAccess grants each DID exactly the listed access, and records what it
// was asked.
type fakeAccess struct {
	held  map[syntax.DID][]habitat_syntax.Access
	asked []string
}

func (f *fakeAccess) Check(
	_ context.Context,
	user syntax.DID,
	a habitat_syntax.Access,
	_ habitat_syntax.SpaceURI,
) (bool, error) {
	f.asked = append(f.asked, string(a))
	for _, h := range f.held[user] {
		if h == a {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeAccess) CheckWrite(
	_ context.Context,
	user syntax.DID,
	_ habitat_syntax.SpaceURI,
) (bool, error) {
	f.asked = append(f.asked, "write")
	for _, h := range f.held[user] {
		if h == habitat_syntax.AccessCreate {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeAccess) checker(*gorm.DB) relationspace.AccessChecker { return f }

// noAccess grants nothing.
func noAccess(*gorm.DB) relationspace.AccessChecker { return &fakeAccess{} }

func TestParseDropsConfiguration(t *testing.T) {
	cfg, err := relationspace.New(noAccess, nil).Parse(json.RawMessage(
		`{"$type":"network.habitat.relationspace.policy","publicRead":true}`))
	require.NoError(t, err)
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.JSONEq(t, `{"$type":"network.habitat.relationspace.policy"}`, string(raw))
}

func TestConfigCheckMapsActions(t *testing.T) {
	alice := syntax.DID("did:plc:alice")
	access := &fakeAccess{held: map[syntax.DID][]habitat_syntax.Access{
		alice: {habitat_syntax.AccessRead, habitat_syntax.AccessCreate},
	}}
	cfg, err := relationspace.New(access.checker, nil).Parse(nil)
	require.NoError(t, err)
	tests := []struct {
		actor  spacepolicy.Actor
		action spacepolicy.Action
		want   bool
		asked  string
	}{
		{spacepolicy.UserActor{DID: alice}, spacepolicy.ActionRead, true, "read"},
		{spacepolicy.UserActor{DID: alice}, spacepolicy.ActionWrite, true, "write"},
		{spacepolicy.UserActor{DID: alice}, spacepolicy.ActionManage, false, "manage:update"},
		{spacepolicy.UserActor{DID: "did:plc:bob"}, spacepolicy.ActionRead, false, "read"},
		{spacepolicy.AnonymousActor{}, spacepolicy.ActionRead, false, ""},
	}
	for _, tt := range tests {
		access.asked = nil
		got, err := cfg.Check(t.Context(), spacepolicy.Request{
			Space: space, Actor: tt.actor, Action: tt.action,
		})
		require.NoError(t, err)
		require.Equal(t, tt.want, got.Allowed, "%v %s", tt.actor, tt.action)
		if tt.asked == "" {
			require.Empty(t, access.asked)
		} else {
			require.Equal(t, []string{tt.asked}, access.asked)
		}
	}
}

func TestType(t *testing.T) {
	p := relationspace.New(noAccess, nil)
	require.Equal(t, relationspace.Type, p.Type())
	cfg, err := p.Parse(nil)
	require.NoError(t, err)
	require.Equal(t, relationspace.Type, cfg.Type())
}

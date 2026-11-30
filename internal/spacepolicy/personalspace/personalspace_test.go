package personalspace_test

import (
	"encoding/json"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/personalspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestParseDropsConfiguration(t *testing.T) {
	cfg, err := personalspace.New().Parse(json.RawMessage(
		`{"$type":"com.atproto.personalspace.policy","publicRead":true}`))
	require.NoError(t, err)
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.JSONEq(t, `{"$type":"com.atproto.personalspace.policy"}`, string(raw))
}

func TestCheckDeniesEveryone(t *testing.T) {
	cfg, err := personalspace.New().Parse(nil)
	require.NoError(t, err)
	space := habitat_syntax.ConstructSpaceURI("did:plc:owner", "com.example.bookmarks", "self")
	for _, actor := range []spacepolicy.Actor{
		spacepolicy.UserActor{DID: syntax.DID("did:plc:alice")},
		spacepolicy.AnonymousActor{},
	} {
		for _, action := range []spacepolicy.Action{
			spacepolicy.ActionRead, spacepolicy.ActionWrite, spacepolicy.ActionManage,
		} {
			got, err := cfg.Check(t.Context(), spacepolicy.Request{
				Space: space, Actor: actor, Action: action,
			})
			require.NoError(t, err)
			require.False(t, got.Allowed, "%T %s", actor, action)
		}
	}
}

func TestType(t *testing.T) {
	p := personalspace.New()
	require.Equal(t, personalspace.Type, p.Type())
	cfg, err := p.Parse(nil)
	require.NoError(t, err)
	require.Equal(t, personalspace.Type, cfg.Type())
}

func TestReadersIsEmpty(t *testing.T) {
	cfg, err := personalspace.New().Parse(nil)
	require.NoError(t, err)
	space := habitat_syntax.ConstructSpaceURI("did:plc:owner", "com.example.bookmarks", "self")
	got, err := cfg.Readers(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, spacepolicy.Audience{}, got)
}

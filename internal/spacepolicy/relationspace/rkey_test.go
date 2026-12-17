package relationspace

import (
	"regexp"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// rkeySafeChars matches the AT Proto record-key charset we rely on:
// base32-lowercase output ([a-z2-7]) is a strict subset of it.
var rkeySafeChars = regexp.MustCompile(`^[a-zA-Z0-9._~-]{1,512}$`)

func TestHashRkeyDiffersOnAnyPart(t *testing.T) {
	base := hashRkey("user", "did:plc:alice", "reader")
	require.NotEqual(t, base, hashRkey("user", "did:plc:bob", "reader"))
	require.NotEqual(t, base, hashRkey("user", "did:plc:alice", "writer"))
	require.NotEqual(t, base, hashRkey("space", "did:plc:alice", "reader"))
	require.Regexp(t, rkeySafeChars, base.String())
}

func TestRelationRkeysAreDeterministic(t *testing.T) {
	alice := syntax.DID("did:plc:alice")
	require.Equal(t, UserRelationRkey(alice), UserRelationRkey(alice))
	require.NotEqual(t, UserRelationRkey(alice), UserRelationRkey("did:plc:bob"))

	team := habitat_syntax.ConstructSpaceURI("did:plc:org", "com.example.team", "eng")
	read, create := habitat_syntax.AccessRead, habitat_syntax.AccessCreate
	require.Equal(t, SpaceRelationRkey(team, read), SpaceRelationRkey(team, read))
	require.NotEqual(t, SpaceRelationRkey(team, read), SpaceRelationRkey(team, create))
	require.Equal(t, hashRkey("space", team.String(), "read"), SpaceRelationRkey(team, read),
		"keyed on the stored access value")
}

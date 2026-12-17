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
	require.Equal(t, userRelationRkey(alice), userRelationRkey(alice))
	require.NotEqual(t, userRelationRkey(alice), userRelationRkey("did:plc:bob"))

	team := habitat_syntax.ConstructSpaceURI("did:plc:org", "com.example.team", "eng")
	require.Equal(t, spaceRelationRkey(team, "reader"), spaceRelationRkey(team, "reader"))
	require.NotEqual(t, spaceRelationRkey(team, "reader"), spaceRelationRkey(team, "writer"))
	// Keys written before relations listed access stay where they were.
	require.Equal(t, syntax.RecordKey(hashRkey("space", team.String(), "reader")),
		spaceRelationRkey(team, "reader"))
}

package relationspace_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	alice = syntax.DID("did:plc:alice")
)

var (
	read   = habitat_syntax.AccessRead
	create = habitat_syntax.AccessCreate
	update = habitat_syntax.AccessUpdate
	del    = habitat_syntax.AccessDelete
	team   = habitat_syntax.ConstructSpaceURI("did:plc:org", "com.example.team", "eng")
	writes = []habitat_syntax.Access{read, create, update, del}
)

func TestParseRelation(t *testing.T) {
	g, ok := relationspace.ParseRelation(habitat_syntax.UserRelationCollection, map[string]any{
		"subject": string(alice), "access": []any{"read", "create"},
	})
	require.True(t, ok)
	require.Equal(t, spacepolicy.Grant{
		Subject: spacepolicy.UserSubject{DID: alice},
		Access:  []habitat_syntax.Access{read, create},
	}, g)

	g, ok = relationspace.ParseRelation(habitat_syntax.SpaceRelationCollection, map[string]any{
		"subject": team.String(), "subjectAccess": "read", "access": []any{"create"},
	})
	require.True(t, ok)
	require.Equal(t, spacepolicy.Grant{
		Subject: spacepolicy.SpaceSubject{Space: team, Access: read},
		Access:  []habitat_syntax.Access{create},
	}, g)
}

func TestParseRelationMalformed(t *testing.T) {
	user := habitat_syntax.UserRelationCollection
	spaceRel := habitat_syntax.SpaceRelationCollection
	tests := []struct {
		name       string
		collection syntax.NSID
		value      map[string]any
	}{
		{"missing subject", user, map[string]any{"access": []any{"read"}}},
		{"bad did", user, map[string]any{"subject": "alice", "access": []any{"read"}}},
		{"unknown access", user, map[string]any{"subject": string(alice), "access": []any{"own"}}},
		{"access not strings", user, map[string]any{"subject": string(alice), "access": []any{1}}},
		{"empty access", user, map[string]any{"subject": string(alice), "access": []any{}}},
		{"duplicate access", user, map[string]any{
			"subject": string(alice), "access": []any{"read", "read"},
		}},
		{"no access", user, map[string]any{"subject": string(alice)}},
		{
			"role instead of access",
			user,
			map[string]any{"subject": string(alice), "relation": "reader"},
		},
		{"role instead of subject access", spaceRel, map[string]any{
			"subject": team.String(), "subjectRole": "reader", "access": []any{"read"},
		}},
		{"bad space", spaceRel, map[string]any{
			"subject": "not a space", "subjectAccess": "read", "access": []any{"read"},
		}},
		{"missing subject access", spaceRel, map[string]any{
			"subject": team.String(), "access": []any{"read"},
		}},
		{"unknown subject access", spaceRel, map[string]any{
			"subject": team.String(), "subjectAccess": "own", "access": []any{"read"},
		}},
		{"wrong collection", "com.example.note", map[string]any{
			"subject": string(alice), "access": []any{"read"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ok := relationspace.ParseRelation(tt.collection, tt.value)
			require.False(t, ok)
		})
	}
}

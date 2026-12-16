package personalspace_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy/personalspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestConfigGrants(t *testing.T) {
	cfg, err := personalspace.New().Parse(nil)
	require.NoError(t, err)
	grants, err := cfg.Grants(t.Context(),
		habitat_syntax.ConstructSpaceURI("did:plc:owner", "com.example.notes", "self"))
	require.NoError(t, err)
	require.Empty(t, grants, "only the authority, which every space has")
}

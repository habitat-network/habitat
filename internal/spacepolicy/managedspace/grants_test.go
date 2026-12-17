package managedspace_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestConfigGrants(t *testing.T) {
	cfg, err := managedspace.New(&fakeChecker{}, nil).Parse(json.RawMessage(
		`{"$type":"com.atproto.managedspace.policy","managingApp":"did:web:app.example#managing"}`))
	require.NoError(t, err)
	grants, err := cfg.Grants(t.Context(),
		habitat_syntax.ConstructSpaceURI("did:plc:owner", "com.example.notes", "self"))
	require.NoError(t, err)
	require.Empty(t, grants, "the managing app decides per request, so nothing can be listed")
}

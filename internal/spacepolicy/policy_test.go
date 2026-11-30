package spacepolicy_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
)

func TestActionString(t *testing.T) {
	require.Equal(t, "read", spacepolicy.ActionRead.String())
	require.Equal(t, "write", spacepolicy.ActionWrite.String())
	require.Equal(t, "manage", spacepolicy.ActionManage.String())
	require.Equal(t, "unknown", spacepolicy.Action(99).String())
}

func TestActorAccount(t *testing.T) {
	did, ok := spacepolicy.UserActor{DID: alice}.Account()
	require.True(t, ok)
	require.Equal(t, alice, did)

	_, ok = spacepolicy.AnonymousActor{}.Account()
	require.False(t, ok)
}

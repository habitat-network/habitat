package syntax

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseAccess(t *testing.T) {
	for _, a := range AllAccess {
		got, err := ParseAccess(string(a))
		require.NoError(t, err)
		require.Equal(t, a, got)
	}
	require.Equal(t, []Access{
		"read", "create", "update", "delete", "manage:update", "manage:delete",
	}, AllAccess, "the stored values")
	require.Equal(t, []Access{AccessCreate, AccessUpdate, AccessDelete}, WriteAccess)

	for _, bad := range []string{"", "write", "manage", "*", "READ", "reader"} {
		_, err := ParseAccess(bad)
		require.ErrorIs(t, err, ErrInvalidAccess, bad)
	}
}

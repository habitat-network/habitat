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

func TestParseAccessList(t *testing.T) {
	got, err := ParseAccessList([]string{"delete", "read", "manage:update"})
	require.NoError(t, err)
	require.Equal(t, []Access{AccessRead, AccessDelete, AccessManageUpdate}, got,
		"in AllAccess order")

	for name, in := range map[string][]string{
		"empty":     nil,
		"unknown":   {"read", "owner"},
		"duplicate": {"read", "read"},
	} {
		_, err := ParseAccessList(in)
		require.ErrorIs(t, err, ErrInvalidAccess, name)
	}
}

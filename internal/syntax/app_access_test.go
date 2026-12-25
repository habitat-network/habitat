package syntax

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAppAccessRkey(t *testing.T) {
	const clientID = "https://app.example.com/client-metadata.json"

	t.Run("is the client id's hash", func(t *testing.T) {
		// Pinned, since changing the derivation orphans existing records.
		rkey, err := AppAccessRkey(clientID)
		require.NoError(t, err)
		require.Equal(
			t,
			"sha256:91f0df295c5e62dd60aa43026d8e571ce2db9b092a10d2846b295ba572609318",
			rkey.String(),
		)
	})

	t.Run("distinct client ids produce distinct rkeys", func(t *testing.T) {
		rkey, err := AppAccessRkey(clientID)
		require.NoError(t, err)
		other, err := AppAccessRkey("https://other.example.com/client-metadata.json")
		require.NoError(t, err)
		require.NotEqual(t, rkey, other)
	})

	t.Run("accepts a client id longer than a record key", func(t *testing.T) {
		// A loopback client id carries its scopes and redirect URIs, so it can
		// be any length.
		_, err := AppAccessRkey("http://localhost?scope=" + strings.Repeat("a", 1000))
		require.NoError(t, err)
	})

	t.Run("rejects an empty client id", func(t *testing.T) {
		_, err := AppAccessRkey("")
		require.Error(t, err)
	})
}

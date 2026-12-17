package encrypt_test

import (
	"bytes"
	"testing"

	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/stretchr/testify/require"
	"github.com/tink-crypto/tink-go/v2/aead"
	"github.com/tink-crypto/tink-go/v2/insecurecleartextkeyset"
	"github.com/tink-crypto/tink-go/v2/keyset"
)

func newKeyset(t *testing.T) []byte {
	t.Helper()
	ks, err := encrypt.GenerateKeyset()
	require.NoError(t, err)
	return ks
}

func newSealer(t *testing.T, ks []byte) *encrypt.Sealer {
	t.Helper()
	s, err := encrypt.NewSealer(ks)
	require.NoError(t, err)
	return s
}

func TestSealerRoundTrip(t *testing.T) {
	s := newSealer(t, newKeyset(t))
	in := map[string]string{"a": "b"}
	token, err := s.Seal("t|1|c", in)
	require.NoError(t, err)

	var out map[string]string
	require.NoError(t, s.Open("t|1|c", token, &out))
	require.Equal(t, in, out)
}

func TestSealerWrongAAD(t *testing.T) {
	s := newSealer(t, newKeyset(t))
	token, err := s.Seal("t|1|c", map[string]string{"a": "b"})
	require.NoError(t, err)

	var out map[string]string
	require.Error(t, s.Open("t|2|c", token, &out))
}

func TestSealerOpensAfterRotation(t *testing.T) {
	k := newKeyset(t)
	old := newSealer(t, k)
	token, err := old.Seal("t|1|c", "secret")
	require.NoError(t, err)

	k2, err := encrypt.RotateKeyset(k)
	require.NoError(t, err)
	rotated := newSealer(t, k2)

	var out string
	require.NoError(t, rotated.Open("t|1|c", token, &out))
	require.Equal(t, "secret", out)
	require.False(t, rotated.SealedWithPrimary(token))

	fresh, err := rotated.Seal("t|1|c", "secret")
	require.NoError(t, err)
	require.True(t, rotated.SealedWithPrimary(fresh))
	// The old sealer still opens nothing new-keyed, but the new token is
	// readable by the rotated sealer only.
	require.Error(t, old.Open("t|1|c", fresh, &out))
}

func TestSealerUnknownKey(t *testing.T) {
	a := newSealer(t, newKeyset(t))
	b := newSealer(t, newKeyset(t))
	token, err := a.Seal("t|1|c", "x")
	require.NoError(t, err)

	var out string
	require.Error(t, b.Open("t|1|c", token, &out))
}

func TestSealedWithPrimaryMalformed(t *testing.T) {
	s := newSealer(t, newKeyset(t))
	require.False(t, s.SealedWithPrimary("!!!"))
	require.False(t, s.SealedWithPrimary(""))
}

func TestNewSealerRejects(t *testing.T) {
	h, err := keyset.NewHandle(aead.AES256GCMKeyTemplate())
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, insecurecleartextkeyset.Write(h, keyset.NewJSONWriter(&buf)))

	for name, in := range map[string][]byte{
		"empty":        nil,
		"invalid json": []byte("{not json"),
		"wrong type":   buf.Bytes(),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := encrypt.NewSealer(in)
			require.Error(t, err)
		})
	}
}

func TestRotateKeysetRejectsBadInput(t *testing.T) {
	_, err := encrypt.RotateKeyset([]byte("nope"))
	require.Error(t, err)
}

func TestTestSealer(t *testing.T) {
	s := encrypt.TestSealer(t)
	token, err := s.Seal("a|b|c", 1)
	require.NoError(t, err)
	var n int
	require.NoError(t, s.Open("a|b|c", token, &n))
	require.Equal(t, 1, n)
}

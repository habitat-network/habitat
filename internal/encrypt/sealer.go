package encrypt

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"

	"github.com/fxamacker/cbor/v2"
	"github.com/tink-crypto/tink-go/v2/aead"
	"github.com/tink-crypto/tink-go/v2/insecurecleartextkeyset"
	"github.com/tink-crypto/tink-go/v2/keyset"
	tinkpb "github.com/tink-crypto/tink-go/v2/proto/tink_go_proto"
	"github.com/tink-crypto/tink-go/v2/tink"
)

const xchachaTypeURL = "type.googleapis.com/google.crypto.tink.XChaCha20Poly1305Key"

// tinkPrefixLen is the Tink output prefix: one version byte then a
// big-endian uint32 key ID.
const tinkPrefixLen = 5

// Sealer encrypts values with Tink AEAD over a keyset of XChaCha20-Poly1305
// keys, binding each ciphertext to caller-supplied associated data.
type Sealer struct {
	aead    tink.AEAD
	primary uint32
}

// NewSealer builds a Sealer from a cleartext Tink JSON keyset. Every key must
// be XChaCha20-Poly1305 with the TINK output prefix.
func NewSealer(keysetJSON []byte) (*Sealer, error) {
	h, err := readKeyset(keysetJSON)
	if err != nil {
		return nil, err
	}
	info := h.KeysetInfo()
	for _, k := range info.GetKeyInfo() {
		if k.GetTypeUrl() != xchachaTypeURL ||
			k.GetOutputPrefixType() != tinkpb.OutputPrefixType_TINK {
			return nil, errors.New(
				"keyset contains a key that is not XChaCha20-Poly1305 with TINK prefix",
			)
		}
	}
	a, err := aead.New(h)
	if err != nil {
		return nil, fmt.Errorf("build aead: %w", err)
	}
	return &Sealer{aead: a, primary: info.GetPrimaryKeyId()}, nil
}

// Seal CBOR-encodes v, encrypts it bound to aad, and returns base64url (no
// padding) of the Tink ciphertext.
func (s *Sealer) Seal(aad string, v any) (string, error) {
	var b bytes.Buffer
	if err := cbor.NewEncoder(&b).Encode(v); err != nil {
		return "", fmt.Errorf("encode: %w", err)
	}
	ct, err := s.aead.Encrypt(b.Bytes(), []byte(aad))
	if err != nil {
		return "", fmt.Errorf("encrypt: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(ct), nil
}

// Open reverses Seal. It fails if aad differs from the one used to seal.
func (s *Sealer) Open(aad, token string, dst any) error {
	ct, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return fmt.Errorf("decode token: %w", err)
	}
	pt, err := s.aead.Decrypt(ct, []byte(aad))
	if err != nil {
		return fmt.Errorf("decrypt: %w", err)
	}
	if err := cbor.NewDecoder(bytes.NewReader(pt)).Decode(dst); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

// SealedWithPrimary reports whether token was sealed with the primary key.
func (s *Sealer) SealedWithPrimary(token string) bool {
	ct, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(ct) < tinkPrefixLen {
		return false
	}
	return binary.BigEndian.Uint32(ct[1:tinkPrefixLen]) == s.primary
}

// GenerateKeyset returns a cleartext JSON keyset with one primary key.
func GenerateKeyset() ([]byte, error) {
	h, err := keyset.NewHandle(aead.XChaCha20Poly1305KeyTemplate())
	if err != nil {
		return nil, fmt.Errorf("generate keyset: %w", err)
	}
	return writeKeyset(h)
}

// RotateKeyset adds a new primary key to the keyset. Old keys stay enabled.
func RotateKeyset(keysetJSON []byte) ([]byte, error) {
	h, err := readKeyset(keysetJSON)
	if err != nil {
		return nil, err
	}
	m := keyset.NewManagerFromHandle(h)
	id, err := m.Add(aead.XChaCha20Poly1305KeyTemplate())
	if err != nil {
		return nil, fmt.Errorf("add key: %w", err)
	}
	if err := m.SetPrimary(id); err != nil {
		return nil, fmt.Errorf("set primary: %w", err)
	}
	nh, err := m.Handle()
	if err != nil {
		return nil, fmt.Errorf("keyset handle: %w", err)
	}
	return writeKeyset(nh)
}

// TestSealer returns a Sealer on a fresh keyset, for tests in other packages.
func TestSealer(t testing.TB) *Sealer {
	t.Helper()
	ks, err := GenerateKeyset()
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSealer(ks)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readKeyset(keysetJSON []byte) (*keyset.Handle, error) {
	if len(keysetJSON) == 0 {
		return nil, errors.New("empty keyset")
	}
	h, err := insecurecleartextkeyset.Read(keyset.NewJSONReader(bytes.NewReader(keysetJSON)))
	if err != nil {
		return nil, fmt.Errorf("read keyset: %w", err)
	}
	return h, nil
}

func writeKeyset(h *keyset.Handle) ([]byte, error) {
	var b bytes.Buffer
	if err := insecurecleartextkeyset.Write(h, keyset.NewJSONWriter(&b)); err != nil {
		return nil, fmt.Errorf("write keyset: %w", err)
	}
	return b.Bytes(), nil
}

package helpers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/fxamacker/cbor/v2"
	"github.com/habitat-network/habitat/internal/credentials"
)

// HMACWebhook verifies webhooks signed with HMAC-SHA256, hex encoded, in
// Header, after Prefix (for example "sha256="). The secret is read from the
// CBOR map in IntegrationConfig.Secret under SecretField. An empty secret
// never verifies.
type HMACWebhook struct {
	Header, Prefix string
	SecretField    string
}

// VerifyWebhook returns credentials.ErrInvalidSignature unless the header
// carries a valid signature of body.
func (h HMACWebhook) VerifyWebhook(src credentials.Source, body []byte, headers http.Header) error {
	var m map[string]string
	if err := cbor.Unmarshal(src.Integration.Secret, &m); err != nil {
		return credentials.ErrInvalidSignature
	}
	secret := m[h.SecretField]
	if secret == "" {
		return credentials.ErrInvalidSignature
	}
	value := headers.Get(h.Header)
	rest, ok := strings.CutPrefix(value, h.Prefix)
	if !ok || rest == "" {
		return credentials.ErrInvalidSignature
	}
	got, err := hex.DecodeString(rest)
	if err != nil {
		return credentials.ErrInvalidSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return credentials.ErrInvalidSignature
	}
	return nil
}

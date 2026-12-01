package credential

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// NotifyTokens issues and checks the opaque tokens sap registers its
// notification endpoint with. A token is an HMAC of the space under a secret
// only sap holds, so it needs no storage: the same token comes back for a space
// on every authorization, as the endpoint and token together identify a
// registration, and confirmRegistration and notifySpaceUpdate are accepted only
// with the token sap issued for their space.
type NotifyTokens struct {
	key []byte
}

// NewNotifyTokens returns an issuer keyed by secret.
func NewNotifyTokens(secret []byte) *NotifyTokens {
	return &NotifyTokens{key: secret}
}

// Token returns the token for space.
func (n *NotifyTokens) Token(space habitat_syntax.SpaceURI) string {
	mac := hmac.New(sha256.New, n.key)
	// Hosts name a space in either URI form; the token is over one of them.
	mac.Write([]byte(space.AtSpace().String()))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Valid reports whether token is the one issued for space.
func (n *NotifyTokens) Valid(space habitat_syntax.SpaceURI, token string) bool {
	return hmac.Equal([]byte(n.Token(space)), []byte(token))
}

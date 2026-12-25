// Package signedtoken parses JWTs that anyone may have sent. go-jose decodes a
// public or private key in a token's header along with the rest, before a
// signature is checked. None of the tokens pear accepts has one, so a token with
// one is refused before go-jose sees it.
//
// Nothing else in pear may call go-jose's own functions for that. Before a token
// goes to a library that does, such as fosite, call [Check].
package signedtoken

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	josejson "github.com/go-jose/go-jose/v3/json"
	"github.com/go-jose/go-jose/v3/jwt"
)

// MaxLength is the length of the longest token accepted. An access token names
// every scope its app was granted, and this has room for hundreds.
const MaxLength = 64 << 10

// ErrRefused means that a token isn't one to parse.
var ErrRefused = fmt.Errorf(
	"not a compact JWT of at most %d characters without a key in its header", MaxLength,
)

// Check returns an error that wraps [ErrRefused] unless token is a compact JWT
// that is fit to be parsed. It doesn't check that the rest of the token can be
// read, or its signature.
func Check(token string) error {
	if len(token) > MaxLength {
		return fmt.Errorf("%w: it has %d", ErrRefused, len(token))
	}
	encoded, _, _ := strings.Cut(token, ".")
	// go-jose skips whitespace anywhere in a token, and padding.
	encoded = strings.TrimRight(strings.Join(strings.Fields(encoded), ""), "=")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("%w: decode header: %w", ErrRefused, err)
	}
	var header map[string]json.RawMessage
	// go-jose's own decoder, or the two could read a header differently.
	// Its error may quote the header, so it isn't passed on.
	if err := josejson.Unmarshal(raw, &header); err != nil || header == nil {
		return fmt.Errorf("%w: its header is not a valid JSON object", ErrRefused)
	}
	if _, ok := header["jwk"]; ok {
		return fmt.Errorf("%w: it has one", ErrRefused)
	}
	return nil
}

// Parse is go-jose's jwt.ParseSigned for a token that [Check] accepts. Like that
// one, it doesn't check the signature.
func Parse(token string) (*jwt.JSONWebToken, error) {
	if err := Check(token); err != nil {
		return nil, err
	}
	return jwt.ParseSigned(token)
}

package syntax

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// AppAccessRkey deterministically derives the record key for a client_id in
// AppAccessCollection and InstallationCollection, so a given client's record is
// directly addressable without a lookup index. The key is "sha256:" and the hex
// SHA-256 of the client_id: a client_id can be longer than the 512 characters a
// record key allows, since a loopback one carries its scopes and redirect URIs.
func AppAccessRkey(clientID string) (syntax.RecordKey, error) {
	if clientID == "" {
		return "", errors.New("empty client id")
	}
	sum := sha256.Sum256([]byte(clientID))
	return syntax.ParseRecordKey("sha256:" + hex.EncodeToString(sum[:]))
}

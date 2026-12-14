package bridge

import (
	"crypto/sha256"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// documentKeyBytes is how much of the hash a document key keeps: 20 bytes,
// 32 base32 characters.
const documentKeyBytes = 20

func keyHash(conn ConnectionID, externalID string) [sha256.Size]byte {
	h := sha256.New()
	h.Write([]byte(conn))
	h.Write([]byte{0})
	h.Write([]byte(externalID))
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// DocumentKey is the record key of the document for externalID: lowercase
// base32 of the first 20 bytes of sha256(conn || 0x00 || externalID), 32
// characters. It is the same for every run, and differs between connections.
func DocumentKey(conn ConnectionID, externalID string) syntax.RecordKey {
	sum := keyHash(conn, externalID)
	return syntax.RecordKey(strings.ToLower(skeyEncoding.EncodeToString(sum[:documentKeyBytes])))
}

// MessageKey is the record key of the message for externalID: a TID at
// createdAt, so messages sort by time. Its 10-bit clock id is taken from the
// first bits of sha256(conn || 0x00 || externalID), so two messages in the same
// microsecond get different keys, and a message always gets the same one.
func MessageKey(conn ConnectionID, externalID string, createdAt time.Time) syntax.RecordKey {
	sum := keyHash(conn, externalID)
	clock := uint(sum[0])<<2 | uint(sum[1])>>6
	return syntax.RecordKey(syntax.NewTIDFromTime(createdAt, clock).String())
}

package relationspace

import (
	"crypto/sha256"
	"encoding/base32"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// hashRkey derives a deterministic, AT-Proto-record-key-safe string from
// parts by hashing their canonical encoding. Parts are NUL-joined before
// hashing: this is safe only because none of our inputs (DIDs, space URIs,
// role strings) can themselves contain a NUL byte, so no two distinct
// part-sequences can ever collide on the same joined byte string. A leading
// type tag (e.g. "user"/"space") disambiguates the two relation kinds.
func hashRkey(parts ...string) syntax.RecordKey {
	h := sha256.New()
	h.Write([]byte(strings.Join(parts, "\x00")))
	sum := h.Sum(nil)
	// 16 bytes (128 bits) keeps the rkey short while making collisions
	// astronomically unlikely for the number of relations ever stored in a
	// single space.
	return syntax.RecordKey(strings.ToLower(rkeyEncoding.EncodeToString(sum[:16])))
}

// Use base32 because it is a subset of the safe symbols in AT Proto rkeys.
var rkeyEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// UserRelationRkey is the record key of subject's userRelation: a space holds
// one per user.
func UserRelationRkey(did syntax.DID) syntax.RecordKey {
	return hashRkey("user", did.String())
}

// SpaceRelationRkey is the record key of the spaceRelation granting to those
// holding subjectAccess on subject: a space holds one per pair.
func SpaceRelationRkey(
	subject habitat_syntax.SpaceURI,
	subjectAccess habitat_syntax.Access,
) syntax.RecordKey {
	return hashRkey("space", subject.String(), string(subjectAccess))
}

package spaces

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"gorm.io/datatypes"
)

// MarshaledRecord is a record value that has been validated against the
// atproto data model and encoded by [MarshalRecord]. It carries every
// representation the store writes, so a write never has to re-encode the
// value: the DAG-CBOR block bytes, the JSON form of the same record, its CID,
// and the blobs it references.
type MarshaledRecord struct {
	cbor  []byte
	json  datatypes.JSON
	cid   cid.Cid
	blobs []atdata.Blob
}

// CBOR returns the record's DAG-CBOR block bytes, the form its CID commits to.
func (r MarshaledRecord) CBOR() []byte { return r.cbor }

// MarshalRecord validates value against the atproto data model and encodes it
// as the CBOR bytes PutRecord expects, along with the record's JSON form, CID,
// and blob references. Callers must run their input through this (or otherwise
// produce an equivalent [MarshaledRecord]) before calling PutRecord.
func MarshalRecord(value any) (MarshaledRecord, error) {
	jsonBytes, err := json.Marshal(value)
	if err != nil {
		return MarshaledRecord{}, fmt.Errorf("failed to marshal value: %w", err)
	}
	// validates against atproto data model
	recordMap, err := atdata.UnmarshalJSON(jsonBytes)
	if err != nil {
		return MarshaledRecord{}, fmt.Errorf("%w: %w", ErrInvalidRecord, err)
	}
	cborBytes, err := atdata.MarshalCBOR(recordMap)
	if err != nil {
		return MarshaledRecord{}, fmt.Errorf("failed to marshal record: %w", err)
	}
	if len(cborBytes) > atdata.MAX_CBOR_RECORD_SIZE {
		return MarshaledRecord{}, ErrRecordTooLarge
	}
	return marshaledFromCanonical(cborBytes, recordMap)
}

// marshaledFromCanonical fills in the representations derived from a record's
// bytes when those bytes are already canonical DRISL, such as a record read
// from a repo archive. recordMap must be cborBytes decoded.
func marshaledFromCanonical(cborBytes []byte, recordMap map[string]any) (MarshaledRecord, error) {
	valueJSON, err := json.Marshal(recordMap)
	if err != nil {
		return MarshaledRecord{}, fmt.Errorf("encode record json: %w", err)
	}
	c, err := cid.NewPrefixV1(cid.DagCBOR, multihash.SHA2_256).Sum(cborBytes)
	if err != nil {
		return MarshaledRecord{}, fmt.Errorf("failed to compute cid: %w", err)
	}
	return MarshaledRecord{
		cbor:  cborBytes,
		json:  datatypes.JSON(valueJSON),
		cid:   c,
		blobs: atdata.ExtractBlobs(recordMap),
	}, nil
}

// cborToJSON re-encodes a CBOR record value as JSON text, for the paths that
// hold a record only as CBOR (remote records) but read it through the JSON
// column.
func cborToJSON(value []byte) (datatypes.JSON, error) {
	record, err := atdata.UnmarshalCBOR(value)
	if err != nil {
		return nil, fmt.Errorf("decode record cbor: %w", err)
	}
	out, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("encode record json: %w", err)
	}
	return datatypes.JSON(out), nil
}

// decode returns the record's value, read from the JSON column.
func (r spaceRecord) decode() (map[string]any, error) {
	return atdata.UnmarshalJSON(r.ValueJSON)
}

// cbor returns the record's DAG-CBOR block bytes, rebuilt from the JSON
// column. The result must hash to the record's stored CID, since the CID
// commits to those exact bytes.
func (r spaceRecord) cbor() ([]byte, error) {
	record, err := r.decode()
	if err != nil {
		return nil, fmt.Errorf("decode record json: %w", err)
	}
	raw, err := atdata.MarshalCBOR(record)
	if err != nil {
		return nil, fmt.Errorf("encode record cbor: %w", err)
	}
	got, err := cid.NewPrefixV1(cid.DagCBOR, multihash.SHA2_256).Sum(raw)
	if err != nil {
		return nil, err
	}
	if got.String() != r.Cid {
		return nil, fmt.Errorf("record json re-encodes to cid %s, want %s", got, r.Cid)
	}
	return raw, nil
}

// revAfter returns the clock's next TID, or the TID just after prev when the
// clock has not passed prev. Each store has its own clock, so a revision
// stored by another instance, whose clock runs ahead, can sort after
// clock.Next(); callers pass the stored head, read under the lock that
// serializes its writers, so the revisions of one repo or space only ever go
// up.
func revAfter(clock *syntax.TIDClock, prev syntax.TID) syntax.TID {
	rev := clock.Next()
	if rev > prev {
		return rev
	}
	return syntax.NewTIDFromInteger(prev.Integer() + 1)
}

// likeEscaper escapes the LIKE wildcards in a value interpolated into a
// pattern, for use with "ESCAPE '\'". A DID can legitimately carry both: a
// did:web holding a port percent-encodes it (did:web:example.com%3A8080), and %
// would otherwise match anything.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeLike(s string) string {
	return likeEscaper.Replace(s)
}

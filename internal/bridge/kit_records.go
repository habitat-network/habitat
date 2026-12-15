package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/rivo/uniseg"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ErrBlobTooLarge is returned by [KitRecords.PutBlob] for a blob over
// [spaces.MaxBlobBytes]. The connector records a failure for the item and
// moves on.
var ErrBlobTooLarge = errors.New("blob is too large")

const (
	// DocumentCollection and MessageCollection are the collections of the
	// records a connector writes.
	DocumentCollection = syntax.NSID("network.habitat.bridge.document")
	MessageCollection  = syntax.NSID("network.habitat.bridge.message")

	// MaxRecordBytes is the largest record the kit writes, as DAG-CBOR.
	MaxRecordBytes = atdata.MAX_CBOR_RECORD_SIZE

	// Limits of the lexicons under lexicons/network/habitat/bridge/: bytes,
	// then graphemes where the lexicon has them.
	maxConnectionBytes   = 64
	maxSourceBytes       = 64
	maxExternalIDBytes   = 1024
	maxAuthorNameBytes   = 2560
	maxAuthorNameGraphs  = 256
	maxTitleBytes        = 5120
	maxTitleGraphs       = 512
	maxMimeTypeBytes     = 255
	maxThreadBytes       = 1024
	maxAttachmentNameLen = 256
	maxAttachments       = 10

	// defaultKeyTries is how many keys, a microsecond apart, a message may try.
	defaultKeyTries = 1024
)

// Origin says where an item came from. The kit fills the origin of the record
// from it, and from the connection; whatever origin the caller put on the
// record is replaced.
type Origin struct {
	ExternalID, URL, AuthorExternalID, AuthorName string
	AuthorDID                                     syntax.DID
}

// messageKeyAt is [MessageKey]; tests replace it to force collisions.
var messageKeyAt = MessageKey

// messageKeyTries is how many keys a message may try; tests shrink it.
var messageKeyTries = defaultKeyTries

// KitRecords writes the records of one space.
type KitRecords struct {
	k     *Kit
	space habitat_syntax.SpaceURI
}

// Records returns the kit's record writer for a space the connection created.
func (k *Kit) Records(space habitat_syntax.SpaceURI) *KitRecords {
	return &KitRecords{k: k, space: space}
}

// PutDocument writes the document of externalID into the space, at its
// [DocumentKey]. It reports whether the record changed: the same content again
// writes nothing. An item recorded in another space is deleted there first.
func (r *KitRecords) PutDocument(
	ctx context.Context, externalID string, doc habitat_api.NetworkHabitatBridgeDocument, o Origin,
) (changed bool, err error) {
	doc.Origin = r.k.stampOrigin(externalID, o)
	doc.Title = clamp(doc.Title, maxTitleBytes, maxTitleGraphs)
	doc.MimeType = clamp(doc.MimeType, maxMimeTypeBytes, 0)
	doc.Text = strings.ToValidUTF8(doc.Text, "")
	value, err := fit(&doc, &doc.Text, &doc.Truncated)
	if err != nil {
		return false, err
	}
	return r.put(ctx, externalID, DocumentCollection,
		1, func(int) syntax.RecordKey { return DocumentKey(r.k.conn.ID, externalID) }, value)
}

// PutMessage writes the message of externalID into the space, at its
// [MessageKey]; see [KitRecords.PutDocument]. A message keeps the key it has
// while that is still one of the keys for its createdAt. When another
// message holds the key, the message takes the next one, a microsecond later,
// up to [defaultKeyTries] of them, so both are stored and sort by time.
func (r *KitRecords) PutMessage(
	ctx context.Context, externalID string, msg habitat_api.NetworkHabitatBridgeMessage, o Origin,
) (changed bool, err error) {
	createdAt, err := syntax.ParseDatetime(msg.CreatedAt)
	if err != nil {
		return false, fmt.Errorf("message %q createdAt: %w", externalID, err)
	}
	msg.Origin = r.k.stampOrigin(externalID, o)
	msg.Thread = clamp(msg.Thread, maxThreadBytes, 0)
	msg.Text = strings.ToValidUTF8(msg.Text, "")
	if len(msg.Attachments) > maxAttachments {
		msg.Attachments = msg.Attachments[:maxAttachments]
	}
	atts := make([]habitat_api.NetworkHabitatBridgeMessageAttachment, len(msg.Attachments))
	for i, a := range msg.Attachments {
		a.Name = clamp(a.Name, maxAttachmentNameLen, 0)
		atts[i] = a
	}
	msg.Attachments = atts
	value, err := fit(&msg, &msg.Text, &msg.Truncated)
	if err != nil {
		return false, err
	}
	at := createdAt.Time()
	return r.put(ctx, externalID, MessageCollection, messageKeyTries,
		func(i int) syntax.RecordKey {
			return messageKeyAt(r.k.conn.ID, externalID, at.Add(time.Duration(i)*time.Microsecond))
		}, value)
}

// stampOrigin builds the origin of a record from the kit and the caller's
// description of the item, clamped to the lexicon's limits.
func (k *Kit) stampOrigin(externalID string, o Origin) habitat_api.NetworkHabitatBridgeDefsOrigin {
	out := habitat_api.NetworkHabitatBridgeDefsOrigin{
		Connection: clamp(string(k.conn.ID), maxConnectionBytes, 0),
		Source:     clamp(k.conn.Source, maxSourceBytes, 0),
		ExternalId: clamp(externalID, maxExternalIDBytes, 0),
		Url:        o.URL,
	}
	if o.AuthorExternalID != "" {
		name := o.AuthorName
		if name == "" {
			name = o.AuthorExternalID
		}
		out.Author = &habitat_api.NetworkHabitatBridgeDefsAuthor{
			ExternalId: clamp(o.AuthorExternalID, maxExternalIDBytes, 0),
			Name:       clamp(name, maxAuthorNameBytes, maxAuthorNameGraphs),
			Did:        string(o.AuthorDID),
		}
	}
	return out
}

// PutBlob stores a blob and returns the reference to put in a record, whose
// mimeType is cut to the lexicon's limit as the record will carry it. The
// fence is checked first. A blob over [spaces.MaxBlobBytes] is
// [ErrBlobTooLarge] and nothing is stored. size is the length the source
// reported; the body is not read past the limit whatever it says.
//
// The blob store is not transactional: the fence is checked first, but a blob
// stored for a record that is then never written stays in the store, which has
// no garbage collection. It is content-addressed, so storing it again costs
// nothing, and it cannot be read through any space that does not reference it.
func (r *KitRecords) PutBlob(
	ctx context.Context, mimeType string, body io.Reader, size int64,
) (*atdata.Blob, error) {
	// The fence first, so a fenced run hears so whatever it sends.
	if err := r.k.write(ctx, func(*gorm.DB) error { return nil }); err != nil {
		return nil, err
	}
	if size > spaces.MaxBlobBytes {
		return nil, ErrBlobTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(body, spaces.MaxBlobBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read blob: %w", err)
	}
	if len(data) > spaces.MaxBlobBytes {
		return nil, ErrBlobTooLarge
	}
	mimeType = clamp(mimeType, maxMimeTypeBytes, 0)
	c, n, err := r.k.deps.Blobs.PutBlob(ctx, mimeType, data)
	if err != nil {
		return nil, fmt.Errorf("store blob: %w", err)
	}
	return &atdata.Blob{Ref: atdata.CIDLink(c), MimeType: mimeType, Size: n}, nil
}

// Delete deletes every record of the item, in every collection, and its item
// rows. An item the connection never wrote is not an error.
func (r *KitRecords) Delete(ctx context.Context, externalID string) error {
	k := r.k
	err := k.write(ctx, func(tx *gorm.DB) error {
		store := k.deps.Spaces.WithTx(tx)
		var rows []Item
		if err := tx.Where("connection = ? AND external_id = ?", k.conn.ID, externalID).
			Order("space, collection").Find(&rows).Error; err != nil {
			return fmt.Errorf("list item rows: %w", err)
		}
		return k.removeItems(ctx, tx, store, rows)
	})
	if err != nil {
		return fmt.Errorf("delete item: %w", err)
	}
	return nil
}

// removeItems deletes the records the rows name, then the rows.
func (k *Kit) removeItems(
	ctx context.Context, tx *gorm.DB, store *spaces.Store, rows []Item,
) error {
	for _, row := range rows {
		_, err := store.ApplyWrites(ctx, row.Space, k.conn.Group, []spaces.Write{{
			Action: spaces.WriteDelete, Collection: row.Collection, Rkey: row.Rkey,
		}})
		// A record or space already gone is what was wanted.
		if err != nil && !errors.Is(err, spaces.ErrRecordNotFound) &&
			!errors.Is(err, spaces.ErrSpaceNotFound) {
			return fmt.Errorf("delete record %s: %w", row.Rkey, err)
		}
		err = tx.Where("connection = ? AND external_id = ? AND collection = ?",
			k.conn.ID, row.ExternalID, row.Collection).Delete(&Item{}).Error
		if err != nil {
			return fmt.Errorf("delete item row: %w", err)
		}
	}
	return nil
}

// put writes value as the record of externalID in collection. key(i) is the
// i-th key the item may take, for i below tries.
func (r *KitRecords) put(
	ctx context.Context,
	externalID string,
	collection syntax.NSID,
	tries int,
	key func(i int) syntax.RecordKey,
	value spaces.MarshaledRecord,
) (bool, error) {
	k := r.k
	sum := sha256.Sum256(value.CBOR())
	hash := hex.EncodeToString(sum[:])
	var changed bool
	err := k.write(ctx, func(tx *gorm.DB) error {
		store := k.deps.Spaces.WithTx(tx)
		changed = false
		row, found, err := ownedSpace(ctx, tx, "connection = ? AND space = ?", k.conn.ID, r.space)
		if err != nil {
			return err
		}
		if !found || row.State != SpaceStateActive {
			return fmt.Errorf("%w: %s", ErrNotOwned, r.space)
		}
		// The repo lock serialises the writers that choose keys in this repo;
		// ApplyWrites takes it anyway, and it is re-entrant in the transaction.
		// Lock order, matching the documented one: the fence's share lock on the
		// connection row (above), then the repo lock, which is last. No grant or
		// bridge_spaces row is locked after it. The unique index on (space,
		// collection, rkey) stays the backstop: a violation fails the job with a
		// plain error, which is retried, and overwrites nothing.
		if err := store.LockRepo(ctx, r.space, k.conn.Group); err != nil {
			return fmt.Errorf("lock repo: %w", err)
		}
		var rows []Item
		if err := tx.Where("connection = ? AND external_id = ?", k.conn.ID, externalID).
			Find(&rows).Error; err != nil {
			return fmt.Errorf("list item rows: %w", err)
		}
		rkey, err := r.chooseKey(tx, externalID, collection, rows, tries, key)
		if err != nil {
			return err
		}
		gen, open, err := readGeneration(ctx, tx, k.conn.ID, genOpenKey)
		if err != nil {
			return err
		}
		// The item's records elsewhere, or under another key, are replaced by
		// this one: they go first, so a reader never sees it in two places.
		var old []Item
		current := Item{Generation: 0}
		haveCurrent := false
		for _, it := range rows {
			switch {
			case it.Space == r.space && it.Collection == collection && it.Rkey == rkey:
				current, haveCurrent = it, true
			case it.Space != r.space || it.Collection == collection:
				old = append(old, it)
			}
		}
		if err := k.removeItems(ctx, tx, store, old); err != nil {
			return err
		}
		item := Item{
			Connection: k.conn.ID, ExternalID: externalID, Collection: collection,
			Space: r.space, Rkey: rkey, ContentHash: hash, Generation: current.Generation,
		}
		if open {
			item.Generation = gen
		}
		if !haveCurrent || current.ContentHash != hash {
			_, err := store.ApplyWrites(ctx, r.space, k.conn.Group, []spaces.Write{{
				Action: spaces.WritePut, Collection: collection, Rkey: rkey, Value: value,
			}})
			if err != nil {
				return fmt.Errorf("write record: %w", err)
			}
			changed = true
		}
		err = tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "connection"}, {Name: "external_id"}, {Name: "collection"},
			},
			DoUpdates: clause.AssignmentColumns(
				[]string{"space", "rkey", "content_hash", "generation"}),
		}).Create(&item).Error
		if err != nil {
			return fmt.Errorf("record item: %w", err)
		}
		return tx.Where("connection = ? AND external_id = ?", k.conn.ID, externalID).
			Delete(&FailureRow{}).Error
	})
	if err != nil {
		return false, fmt.Errorf("put record: %w", err)
	}
	return changed, nil
}

// chooseKey picks the key of the item: the one it already has in this space
// and collection if that is still among the first tries keys, else the first of
// them no other item holds.
func (r *KitRecords) chooseKey(
	tx *gorm.DB, externalID string, collection syntax.NSID, rows []Item,
	tries int, key func(i int) syntax.RecordKey,
) (syntax.RecordKey, error) {
	for i := range tries {
		for _, it := range rows {
			if it.Space == r.space && it.Collection == collection && it.Rkey == key(i) {
				return it.Rkey, nil
			}
		}
	}
	keys := make([]syntax.RecordKey, tries)
	for i := range keys {
		keys[i] = key(i)
	}
	var held []syntax.RecordKey
	err := tx.Model(&Item{}).
		Where("space = ? AND collection = ? AND rkey IN ? AND NOT (connection = ? AND external_id = ?)",
			r.space, collection, keys, r.k.conn.ID, externalID).
		Pluck("rkey", &held).Error
	if err != nil {
		return "", fmt.Errorf("check record keys: %w", err)
	}
	for _, c := range keys {
		if !slices.Contains(held, c) {
			return c, nil
		}
	}
	return "", fmt.Errorf("no free record key for %q in %d tries", externalID, tries)
}

// fit marshals value, whose text field is *text, cutting the text when the
// record does not fit both [MaxRecordBytes] as DAG-CBOR and
// [atdata.MAX_JSON_RECORD_SIZE] as JSON: to the longest prefix, ending on a
// grapheme boundary, with which it fits, and setting *truncated. Text that
// inflates in JSON ("<" is six bytes there) is cut by what it costs encoded,
// not by its own length.
func fit(value any, text *string, truncated *bool) (spaces.MarshaledRecord, error) {
	ok, err := fits(value, text)
	if err != nil {
		return spaces.MarshaledRecord{}, err
	}
	if ok {
		return spaces.MarshalRecord(value)
	}
	full := *text
	*truncated = true
	// The longest fitting prefix, by binary search over its length: a longer
	// prefix never encodes shorter. lo always fits, hi never does.
	// The text is valid UTF-8, so each candidate is cut between runes.
	lo, hi := 0, len(full)
	for {
		mid := runeFloor(full, lo+(hi-lo)/2)
		if mid <= lo {
			_, size := utf8.DecodeRuneInString(full[lo:])
			mid = lo + size
		}
		if mid >= hi {
			break
		}
		*text = full[:mid]
		ok, err := fits(value, text)
		if err != nil {
			return spaces.MarshaledRecord{}, err
		}
		if ok {
			lo = mid
		} else {
			hi = mid
		}
	}
	*text = full[:graphemeFloor(full, lo)]
	ok, err = fits(value, text)
	if err != nil {
		return spaces.MarshaledRecord{}, err
	}
	if !ok {
		return spaces.MarshaledRecord{}, spaces.ErrRecordTooLarge
	}
	return spaces.MarshalRecord(value)
}

// fits reports whether value, whose text field is *text, fits both limits.
func fits(value any, text *string) (bool, error) {
	cborSize, jsonSize, err := recordSizes(value, text)
	if err != nil {
		return false, err
	}
	return cborSize <= MaxRecordBytes && jsonSize <= atdata.MAX_JSON_RECORD_SIZE, nil
}

// runeFloor returns the largest n' <= n at which s can be cut between runes.
func runeFloor(s string, n int) int {
	for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// graphemeFloor returns the length of the longest prefix of s, at most n
// bytes, that ends on a grapheme boundary.
func graphemeFloor(s string, n int) int {
	pos, state := 0, -1
	rest := s
	for rest != "" {
		var cluster string
		cluster, rest, _, state = uniseg.FirstGraphemeClusterInString(rest, state)
		if pos+len(cluster) > n {
			break
		}
		pos += len(cluster)
	}
	return pos
}

// recordSizes returns the length of value as DAG-CBOR and as JSON. It never
// hands a huge text to the atproto decoder, which would refuse it: the CBOR
// size is that of the record with a one-byte text, plus what the real text
// adds.
func recordSizes(value any, text *string) (cborSize, jsonSize int, err error) {
	full, err := json.Marshal(value)
	if err != nil {
		return 0, 0, fmt.Errorf("marshal record: %w", err)
	}
	orig := *text
	*text = "x"
	defer func() { *text = orig }()
	small, err := json.Marshal(value)
	if err != nil {
		return 0, 0, fmt.Errorf("marshal record: %w", err)
	}
	m, err := atdata.UnmarshalJSON(small)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %w", spaces.ErrInvalidRecord, err)
	}
	cbor, err := atdata.MarshalCBOR(m)
	if err != nil {
		return 0, 0, fmt.Errorf("marshal record: %w", err)
	}
	// A CBOR text string is a header of 1, 2, 3 or 5 bytes, then the bytes.
	header := 1
	switch n := len(orig); {
	case n >= 1<<16:
		header = 5
	case n >= 1<<8:
		header = 3
	case n >= 24:
		header = 2
	}
	return len(cbor) - 2 + header + len(orig), len(full), nil
}

// clamp cuts s, at a grapheme boundary, to at most maxBytes bytes and, when
// maxGraphemes is not 0, that many graphemes. Invalid UTF-8 is dropped.
func clamp(s string, maxBytes, maxGraphemes int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= maxBytes && (maxGraphemes == 0 || uniseg.GraphemeClusterCount(s) <= maxGraphemes) {
		return s
	}
	var out bytes.Buffer
	n := 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		if out.Len()+len(g.Str()) > maxBytes || (maxGraphemes != 0 && n >= maxGraphemes) {
			break
		}
		out.WriteString(g.Str())
		n++
	}
	return out.String()
}

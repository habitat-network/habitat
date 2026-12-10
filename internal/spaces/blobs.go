package spaces

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gocloud.dev/blob"
	"gocloud.dev/gcerrors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"

	// Registered blob drivers, selected by the bucket connection string scheme:
	// s3:// , gs:// , azblob:// , file:// , mem:// . Credentials are supplied
	// inline in the connection string (see gocloud.dev/blob driver docs).
	_ "gocloud.dev/blob/fileblob"
	_ "gocloud.dev/blob/gcsblob"
	_ "gocloud.dev/blob/memblob"
	_ "gocloud.dev/blob/s3blob"
)

// MaxBlobBytes is the largest blob that can be uploaded, and the largest the
// MCP blob resource and "get_blob" tool will return.
const MaxBlobBytes = 5 << 20

// ErrBlobNotFound is returned when a blob with the requested CID is not present
// in the store.
var ErrBlobNotFound = errors.New("blob not found")

// BlobStore persists blob bytes content-addressed by their CID. Blobs are
// global to the store (keyed only by CID); permission enforcement happens at
// the space layer that references them.
type BlobStore interface {
	// PutBlob stores data under its computed CID, returning the CID and byte
	// size. Storing identical content again is idempotent.
	PutBlob(ctx context.Context, mimeType string, data []byte) (cid.Cid, int64, error)
	// GetBlob returns a blob's stored bytes and mime type by CID, or
	// ErrBlobNotFound if it is not present.
	GetBlob(ctx context.Context, c cid.Cid) (mimeType string, data []byte, err error)
}

// BlobReferencer reports whether a record in a space, or in one repo of it,
// references a blob. [Store] implements it.
type BlobReferencer interface {
	BlobReferenced(ctx context.Context, space habitat_syntax.SpaceURI, c cid.Cid) (bool, error)
	RepoBlobReferenced(
		ctx context.Context, space habitat_syntax.SpaceURI, repo syntax.DID, c cid.Cid,
	) (bool, error)
}

// SpaceBlobs reads blobs as part of a space. A [BlobStore] is keyed by CID
// alone, so every read on behalf of a caller goes through here: knowing a
// blob's CID and being able to read some space is not enough to read the
// blob, the space has to reference it.
type SpaceBlobs struct {
	refs  BlobReferencer
	blobs BlobStore
}

// NewSpaceBlobs returns a SpaceBlobs that reads from blobs what refs says a
// space references.
func NewSpaceBlobs(refs BlobReferencer, blobs BlobStore) *SpaceBlobs {
	return &SpaceBlobs{refs: refs, blobs: blobs}
}

// GetBlob returns the stored bytes and mime type of the blob c if a record in
// space references it. A blob the space does not reference yields
// ErrBlobNotFound, the same as one that is not stored, so a caller cannot
// learn whether a blob exists elsewhere. It does not check that the caller may
// read space; callers authorize that first.
func (b *SpaceBlobs) GetBlob(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	c cid.Cid,
) (mimeType string, data []byte, err error) {
	referenced, err := b.refs.BlobReferenced(ctx, space, c)
	return b.ifReferenced(ctx, c, referenced, err)
}

// GetRepoBlob is [SpaceBlobs.GetBlob] for a caller that may read only repo
// in space: a blob only other repos' records reference yields
// ErrBlobNotFound.
func (b *SpaceBlobs) GetRepoBlob(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	c cid.Cid,
) (mimeType string, data []byte, err error) {
	referenced, err := b.refs.RepoBlobReferenced(ctx, space, repo, c)
	return b.ifReferenced(ctx, c, referenced, err)
}

// ifReferenced returns the blob c when the reference check found it
// referenced, and ErrBlobNotFound when it did not.
func (b *SpaceBlobs) ifReferenced(
	ctx context.Context, c cid.Cid, referenced bool, err error,
) (string, []byte, error) {
	if err != nil {
		return "", nil, fmt.Errorf("check blob reference: %w", err)
	}
	if !referenced {
		return "", nil, ErrBlobNotFound
	}
	return b.blobs.GetBlob(ctx, c)
}

// bucketBlobStore is a BlobStore backed by a gocloud.dev blob.Bucket, so the
// backing store (S3, GCS, Azure, local filesystem, in-memory) is chosen by the
// bucket connection string rather than by code.
type bucketBlobStore struct {
	bucket *blob.Bucket
}

// NewBlobStore wraps an opened gocloud blob.Bucket as a BlobStore.
func NewBlobStore(bucket *blob.Bucket) BlobStore {
	return &bucketBlobStore{bucket: bucket}
}

func (b *bucketBlobStore) PutBlob(
	ctx context.Context,
	mimeType string,
	data []byte,
) (_ cid.Cid, _ int64, err error) {
	ctx, span := tracer.Start(ctx, "spaces.PutBlob", trace.WithAttributes(
		blobMimeTypeKey.String(mimeType),
		attribute.Int("habitat.blob.size", len(data)),
	))
	defer func() { telemetry.End(span, err) }()
	// "blessed" blob CID: CIDv1, raw codec, sha-256. https://atproto.com/specs/blob
	c, err := cid.NewPrefixV1(cid.Raw, multihash.SHA2_256).Sum(data)
	if err != nil {
		return cid.Undef, 0, fmt.Errorf("compute blob cid: %w", err)
	}
	span.SetAttributes(blobCIDKey.String(c.String()))

	w, err := b.bucket.NewWriter(ctx, c.String(), &blob.WriterOptions{ContentType: mimeType})
	if err != nil {
		return cid.Undef, 0, fmt.Errorf("open blob writer: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return cid.Undef, 0, fmt.Errorf("write blob: %w", err)
	}
	if err := w.Close(); err != nil {
		return cid.Undef, 0, fmt.Errorf("close blob writer: %w", err)
	}
	return c, int64(len(data)), nil
}

func (b *bucketBlobStore) GetBlob(
	ctx context.Context,
	c cid.Cid,
) (_ string, _ []byte, err error) {
	ctx, span := tracer.Start(ctx, "spaces.GetBlob", trace.WithAttributes(
		blobCIDKey.String(c.String()),
	))
	defer func() {
		// A missing blob is an answer, not a failure.
		if errors.Is(err, ErrBlobNotFound) {
			span.SetAttributes(attribute.Bool("habitat.blob.found", false))
			span.End()
			return
		}
		telemetry.End(span, err)
	}()
	r, err := b.bucket.NewReader(ctx, c.String(), nil)
	if err != nil {
		if gcerrors.Code(err) == gcerrors.NotFound {
			return "", nil, ErrBlobNotFound
		}
		return "", nil, fmt.Errorf("open blob reader: %w", err)
	}
	defer func() { _ = r.Close() }()

	data, err := io.ReadAll(r)
	if err != nil {
		return "", nil, fmt.Errorf("read blob: %w", err)
	}
	span.SetAttributes(
		blobMimeTypeKey.String(r.ContentType()),
		attribute.Int("habitat.blob.size", len(data)),
	)
	return r.ContentType(), data, nil
}

// Blob span attributes.
const (
	blobCIDKey      = attribute.Key("habitat.blob.cid")
	blobMimeTypeKey = attribute.Key("habitat.blob.mime_type")
)

// blobRef tracks which record within a space references a blob CID.
// getBlob uses it to authorize a request: a cid is readable if it is
// referenced by some record in the space the caller can already read.
// The write path (applyWrites) keeps it in sync by clearing a record's prior
// refs and re-inserting the ones extracted from its new value on every write.
type blobRef struct {
	Cid string `gorm:"primaryKey"`
	// SpaceRef holds the parts of Space and is the key
	SpaceRef   habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo       syntax.DID                   `gorm:"primaryKey"`
	Collection syntax.NSID                  `gorm:"primaryKey"`
	Rkey       syntax.RecordKey             `gorm:"primaryKey"`
}

// setBlobRefs replaces the blob references held by one record with blobs; nil
// clears them, as when the record is deleted.
func setBlobRefs(
	tx *gorm.DB,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	blobs []atdata.Blob,
) error {
	if err := tx.
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ? AND collection = ? AND rkey = ?", repo, collection, rkey).
		Delete(&blobRef{}).Error; err != nil {
		return fmt.Errorf("failed to clear blob refs: %w", err)
	}
	if len(blobs) == 0 {
		return nil
	}
	refs := make([]blobRef, len(blobs))
	for i, b := range blobs {
		refs[i] = blobRef{
			Cid:        b.Ref.CID().String(),
			SpaceRef:   habitat_syntax.ToModel(space),
			Repo:       repo,
			Collection: collection,
			Rkey:       rkey,
		}
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&refs).Error; err != nil {
		return fmt.Errorf("failed to save blob refs: %w", err)
	}
	return nil
}

// BackfillBlobRefs inserts the blobRef rows for live records written before
// blob references were tracked, so their blobs stay readable through getBlob.
// It rebuilds each record's refs from its stored value, so it is safe to run
// more than once.
func BackfillBlobRefs(tx *gorm.DB) error {
	// spaceRecord has a composite primary key, which FindInBatches can't page
	// by, so page by rev. This runs as a migration from before the oplog,
	// when every write took its own rev and the column was unique.
	const batchSize = 500
	var after syntax.TID
	for {
		var records []spaceRecord
		if err := tx.Where("rev > ?", after).Order("rev").Limit(batchSize).
			Find(&records).Error; err != nil {
			return fmt.Errorf("backfill blob refs: list records: %w", err)
		}
		for _, r := range records {
			parsed, err := r.decode()
			if err != nil {
				return fmt.Errorf("backfill blob refs: decode record %s/%s/%s/%s: %w",
					r.SpaceRef.URI(), r.Repo, r.Collection, r.Rkey, err)
			}
			if err := setBlobRefs(
				tx, r.SpaceRef.URI(), r.Repo, r.Collection, r.Rkey, atdata.ExtractBlobs(parsed),
			); err != nil {
				return fmt.Errorf("backfill blob refs: %w", err)
			}
		}
		if len(records) < batchSize {
			return nil
		}
		after = records[len(records)-1].Rev
	}
}

// BlobReferenced reports whether cid is referenced by some record within
// space, so getBlob can authorize a request without exposing which
// record does the referencing.
func (s *Store) BlobReferenced(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	c cid.Cid,
) (bool, error) {
	return blobReferenced(s.db.WithContext(ctx).Scopes(habitat_syntax.InSpace(space)), c)
}

// RepoBlobReferenced reports whether cid is referenced by some record of
// repo within space, for a caller that may read only that repo.
func (s *Store) RepoBlobReferenced(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	c cid.Cid,
) (bool, error) {
	return blobReferenced(s.db.WithContext(ctx).
		Scopes(habitat_syntax.InSpace(space)).Where("repo = ?", repo.String()), c)
}

// blobReferenced reports whether one of the references q selects is to c.
func blobReferenced(q *gorm.DB, c cid.Cid) (bool, error) {
	var ref blobRef
	err := q.Where("cid = ?", c.String()).First(&ref).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("check blob reference: %w", err)
	}
	return true, nil
}

// ListBlobCIDs returns the distinct blob CIDs referenced by records in one
// repo of a space, in ascending order. after is an exclusive lower bound (the
// previous page's last CID, empty for the first page) and limit caps the page.
func (s *Store) ListBlobCIDs(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	after string,
	limit int,
) ([]string, error) {
	q := s.db.WithContext(ctx).Model(&blobRef{}).
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ?", repo.String())
	if after != "" {
		q = q.Where("cid > ?", after)
	}
	var cids []string
	if err := q.Distinct("cid").Order("cid ASC").Limit(limit).
		Pluck("cid", &cids).Error; err != nil {
		return nil, fmt.Errorf("list blob cids: %w", err)
	}
	return cids, nil
}

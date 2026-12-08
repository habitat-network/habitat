package spaces

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gocloud.dev/blob"
	"gocloud.dev/gcerrors"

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

// BlobReferencer reports whether a record in a space references a blob.
// [Store] implements it.
type BlobReferencer interface {
	BlobReferenced(ctx context.Context, space habitat_syntax.SpaceURI, c cid.Cid) (bool, error)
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

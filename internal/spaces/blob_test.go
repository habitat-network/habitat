package spaces

import (
	"context"
	"errors"
	"testing"

	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"github.com/stretchr/testify/require"
	"gocloud.dev/blob"
	"gocloud.dev/blob/memblob"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// setupBlobStore returns a BlobStore backed by an in-memory bucket, and a
// teardown function that closes it.
func setupBlobStore(t *testing.T) (BlobStore, func()) {
	t.Helper()
	bucket := memblob.OpenBucket(nil)
	return NewBlobStore(bucket), func() {
		_ = bucket.Close()
	}
}

func TestBlobStorePutGet(t *testing.T) {
	t.Parallel()

	store, teardown := setupBlobStore(t)
	defer teardown()

	ctx := context.Background()
	data := []byte("hello blob")

	c, size, err := store.PutBlob(ctx, "text/plain", data)
	require.NoError(t, err)
	require.Equal(t, int64(len(data)), size)

	wantCID, err := cid.NewPrefixV1(cid.Raw, multihash.SHA2_256).Sum(data)
	require.NoError(t, err)
	require.Equal(t, wantCID, c)

	gotMime, gotData, err := store.GetBlob(ctx, c)
	require.NoError(t, err)
	require.Equal(t, "text/plain", gotMime)
	require.Equal(t, data, gotData)
}

func TestBlobStorePutIdempotent(t *testing.T) {
	t.Parallel()

	store, teardown := setupBlobStore(t)
	defer teardown()

	ctx := context.Background()
	data := []byte("duplicate content")

	c1, size1, err := store.PutBlob(ctx, "text/plain", data)
	require.NoError(t, err)
	c2, size2, err := store.PutBlob(ctx, "text/plain", data)
	require.NoError(t, err)

	require.Equal(t, c1, c2)
	require.Equal(t, size1, size2)

	_, gotData, err := store.GetBlob(ctx, c1)
	require.NoError(t, err)
	require.Equal(t, data, gotData)
}

func TestBlobStoreGetNotFound(t *testing.T) {
	t.Parallel()

	store, teardown := setupBlobStore(t)
	defer teardown()

	ctx := context.Background()
	missingCID, err := cid.NewPrefixV1(cid.Raw, multihash.SHA2_256).Sum([]byte("never stored"))
	require.NoError(t, err)

	_, _, err = store.GetBlob(ctx, missingCID)
	require.ErrorIs(t, err, ErrBlobNotFound)
}

func TestBlobStoreEmptyData(t *testing.T) {
	t.Parallel()

	store, teardown := setupBlobStore(t)
	defer teardown()

	ctx := context.Background()

	c, size, err := store.PutBlob(ctx, "application/octet-stream", []byte{})
	require.NoError(t, err)
	require.Equal(t, int64(0), size)

	gotMime, gotData, err := store.GetBlob(ctx, c)
	require.NoError(t, err)
	require.Equal(t, "application/octet-stream", gotMime)
	require.Empty(t, gotData)
}

func TestBlobStoreDistinctContentDistinctCIDs(t *testing.T) {
	t.Parallel()

	store, teardown := setupBlobStore(t)
	defer teardown()

	ctx := context.Background()

	c1, _, err := store.PutBlob(ctx, "text/plain", []byte("content a"))
	require.NoError(t, err)
	c2, _, err := store.PutBlob(ctx, "text/plain", []byte("content b"))
	require.NoError(t, err)

	require.NotEqual(t, c1, c2)
}

// fakeBlobReferencer is a BlobReferencer over a fixed set of references, one
// blob per space.
type fakeBlobReferencer struct {
	refs map[habitat_syntax.SpaceURI]cid.Cid
	err  error
}

func (f fakeBlobReferencer) BlobReferenced(
	_ context.Context, space habitat_syntax.SpaceURI, c cid.Cid,
) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	got, ok := f.refs[space]
	return ok && got.Equals(c), nil
}

func TestSpaceBlobsGetBlob(t *testing.T) {
	t.Parallel()

	store, teardown := setupBlobStore(t)
	defer teardown()

	ctx := context.Background()
	spaceA := habitat_syntax.SpaceURI("at://did:plc:owner/space/network.habitat.test/a")
	spaceB := habitat_syntax.SpaceURI("at://did:plc:owner/space/network.habitat.test/b")
	c, _, err := store.PutBlob(ctx, "text/plain", []byte("belongs to a"))
	require.NoError(t, err)
	missing, err := cid.NewPrefixV1(cid.Raw, multihash.SHA2_256).Sum([]byte("never stored"))
	require.NoError(t, err)

	blobs := NewSpaceBlobs(fakeBlobReferencer{
		refs: map[habitat_syntax.SpaceURI]cid.Cid{spaceA: c},
	}, store)

	t.Run("returns a blob the space references", func(t *testing.T) {
		mimeType, data, err := blobs.GetBlob(ctx, spaceA, c)
		require.NoError(t, err)
		require.Equal(t, "text/plain", mimeType)
		require.Equal(t, []byte("belongs to a"), data)
	})

	t.Run("a blob the space does not reference is not found", func(t *testing.T) {
		_, _, err := blobs.GetBlob(ctx, spaceB, c)
		require.ErrorIs(t, err, ErrBlobNotFound)
	})

	t.Run("a referenced blob missing from the store is not found", func(t *testing.T) {
		dangling := NewSpaceBlobs(fakeBlobReferencer{
			refs: map[habitat_syntax.SpaceURI]cid.Cid{spaceA: missing},
		}, store)
		_, _, err := dangling.GetBlob(ctx, spaceA, missing)
		require.ErrorIs(t, err, ErrBlobNotFound)
	})

	t.Run("a failed reference check is an error, not a miss", func(t *testing.T) {
		failing := NewSpaceBlobs(fakeBlobReferencer{err: errors.New("db down")}, store)
		_, _, err := failing.GetBlob(ctx, spaceA, c)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrBlobNotFound)
	})
}

// A self-hosted pear picks its blob store with a URL, so every cloud's driver has
// to be registered. Opening a bucket does not connect to it.
func TestBlobDriversRegistered(t *testing.T) {
	t.Parallel()

	for _, scheme := range []string{"s3", "gs", "azblob", "file", "mem"} {
		require.True(t, blob.DefaultURLMux().ValidBucketScheme(scheme), scheme)
	}
}

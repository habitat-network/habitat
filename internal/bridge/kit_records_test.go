package bridge_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"github.com/stretchr/testify/require"

	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func doc(title, text string) habitat_api.NetworkHabitatBridgeDocument {
	return habitat_api.NetworkHabitatBridgeDocument{
		Title: title, Text: text, CreatedAt: "2026-12-01T10:00:00Z",
	}
}

func getRecord(
	t *testing.T, env *bridgetest.Env, space habitat_syntax.SpaceURI,
	collection syntax.NSID, rkey syntax.RecordKey,
) (*spaces.Record, error) {
	t.Helper()
	return env.Spaces.GetRecord(t.Context(), space, env.Group, collection, rkey)
}

func TestDocumentKeyDeterministic(t *testing.T) {
	a := bridge.DocumentKey("aaaa", "doc-1")
	require.Equal(t, a, bridge.DocumentKey("aaaa", "doc-1"))
	require.NotEqual(t, a, bridge.DocumentKey("aaaa", "doc-2"))
	require.NotEqual(t, a, bridge.DocumentKey("bbbb", "doc-1"))
	require.Len(t, a, 32)
	_, err := syntax.ParseRecordKey(string(a))
	require.NoError(t, err)
}

func TestMessageKeySortsByTime(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	first := bridge.MessageKey("aaaa", "m1", at)
	second := bridge.MessageKey("aaaa", "m2", at.Add(time.Second))
	require.Less(t, string(first), string(second))
	require.Equal(t, first, bridge.MessageKey("aaaa", "m1", at))
	require.NotEqual(t, first, bridge.MessageKey("aaaa", "m2", at))
	_, err := syntax.ParseTID(string(first))
	require.NoError(t, err)
}

func TestPutDocumentStampsOrigin(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())

	d := doc("Plan", "text")
	d.Origin.Connection = "forged"
	d.Origin.Source = "forged"
	changed, err := k.Records(space).PutDocument(t.Context(), "doc-1", d, bridge.Origin{
		URL: "https://fake.test/doc-1", AuthorExternalID: "u1", AuthorDID: "did:plc:ana",
	})
	require.NoError(t, err)
	require.True(t, changed)

	rec, err := getRecord(t, env, space, bridge.DocumentCollection,
		bridge.DocumentKey(env.Conn.ID, "doc-1"))
	require.NoError(t, err)
	origin, ok := rec.Value["origin"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, string(env.Conn.ID), origin["connection"])
	require.Equal(t, bridgetest.SourceName, origin["source"])
	require.Equal(t, "doc-1", origin["externalId"])
	// No author name: the external id stands in, as the lexicon requires one.
	require.Equal(t, map[string]any{"externalId": "u1", "name": "u1", "did": "did:plc:ana"},
		withoutType(origin["author"]))
}

func withoutType(v any) map[string]any {
	m, _ := v.(map[string]any)
	delete(m, "$type")
	return m
}

func TestPutOmitsAuthorWithoutExternalID(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	_, err := k.Records(space).PutDocument(t.Context(), "d", doc("T", ""),
		bridge.Origin{AuthorName: "Ana"})
	require.NoError(t, err)
	rec, err := getRecord(t, env, space, bridge.DocumentCollection,
		bridge.DocumentKey(env.Conn.ID, "d"))
	require.NoError(t, err)
	origin, ok := rec.Value["origin"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, origin, "author")
}

func TestPutIsIdempotent(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	key := bridge.DocumentKey(env.Conn.ID, "d")
	r := k.Records(space)

	changed, err := r.PutDocument(t.Context(), "d", doc("T", "one"), bridge.Origin{})
	require.NoError(t, err)
	require.True(t, changed)
	before, err := getRecord(t, env, space, bridge.DocumentCollection, key)
	require.NoError(t, err)
	notified := len(env.Notifier.Writes)

	changed, err = r.PutDocument(t.Context(), "d", doc("T", "one"), bridge.Origin{})
	require.NoError(t, err)
	require.False(t, changed)
	after, err := getRecord(t, env, space, bridge.DocumentCollection, key)
	require.NoError(t, err)
	require.Equal(t, before.Rev, after.Rev)
	require.Len(t, env.Notifier.Writes, notified)

	changed, err = r.PutDocument(t.Context(), "d", doc("T", "two"), bridge.Origin{})
	require.NoError(t, err)
	require.True(t, changed)
}

func TestPutTruncatesOversizedText(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	// Multi-byte text, so the cut must land on a character boundary.
	text := strings.Repeat("日本語", 2<<20/9+1)
	require.Greater(t, len(text), 2<<20)

	changed, err := k.Records(space).PutDocument(t.Context(), "big", doc("Big", text),
		bridge.Origin{})
	require.NoError(t, err)
	require.True(t, changed)

	rec, err := getRecord(t, env, space, bridge.DocumentCollection,
		bridge.DocumentKey(env.Conn.ID, "big"))
	require.NoError(t, err)
	require.Equal(t, true, rec.Value["truncated"])
	stored, ok := rec.Value["text"].(string)
	require.True(t, ok)
	require.Less(t, len(stored), 1<<20)
	require.Greater(t, len(stored), 1<<20-1024)
	require.True(t, strings.HasPrefix(text, stored))
}

func TestPutMessageTruncatesOversizedText(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	msg := habitat_api.NetworkHabitatBridgeMessage{
		Text: strings.Repeat("x", 3<<20), CreatedAt: "2026-12-01T10:00:00Z",
	}
	_, err := k.Records(space).PutMessage(t.Context(), "m", msg, bridge.Origin{})
	require.NoError(t, err)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rec, err := getRecord(t, env, space, bridge.MessageCollection,
		bridge.MessageKey(env.Conn.ID, "m", at))
	require.NoError(t, err)
	require.Equal(t, true, rec.Value["truncated"])
}

func TestPutClampsTitle(t *testing.T) {
	tests := []struct {
		name     string
		title    string
		maxBytes int
	}{
		{"ascii", strings.Repeat("a", 5000), 512},
		// 4-byte graphemes: the 5120 byte limit is not what binds.
		{"emoji", strings.Repeat("😀", 2000), 2048},
		// A grapheme of many code points is never cut in two.
		{"combined", strings.Repeat("e\u0301", 3000), 1536},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := bridgetest.NewEnv(t)
			k := env.Kit()
			space := createSpace(t, k, "s", memberPolicy())
			_, err := k.Records(space).PutDocument(t.Context(), "d", doc(tc.title, ""),
				bridge.Origin{})
			require.NoError(t, err)
			rec, err := getRecord(t, env, space, bridge.DocumentCollection,
				bridge.DocumentKey(env.Conn.ID, "d"))
			require.NoError(t, err)
			stored, ok := rec.Value["title"].(string)
			require.True(t, ok)
			require.Len(t, stored, tc.maxBytes)
			require.True(t, strings.HasPrefix(tc.title, stored))
		})
	}
}

func TestPutClampsBytesBesideGraphemes(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	// 3-byte graphemes under 512 graphemes would be 1536 bytes: fine. The
	// author name's 256 graphemes of 4 bytes is 1024 bytes: also under 2560.
	_, err := k.Records(space).PutDocument(t.Context(), "d", doc("T", ""), bridge.Origin{
		AuthorExternalID: "u", AuthorName: strings.Repeat("😀", 1000),
	})
	require.NoError(t, err)
	rec, err := getRecord(t, env, space, bridge.DocumentCollection,
		bridge.DocumentKey(env.Conn.ID, "d"))
	require.NoError(t, err)
	origin, ok := rec.Value["origin"].(map[string]any)
	require.True(t, ok)
	author := withoutType(origin["author"])
	require.Len(t, author["name"], 1024)
}

func TestPutBlobTooLarge(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	r := k.Records(space)
	data := bytes.Repeat([]byte{7}, spaces.MaxBlobBytes+1)

	_, err := r.PutBlob(t.Context(), "application/pdf", bytes.NewReader(data), int64(len(data)))
	require.ErrorIs(t, err, bridge.ErrBlobTooLarge)
	// A source that reports no size is read only as far as the limit.
	_, err = r.PutBlob(t.Context(), "application/pdf", bytes.NewReader(data), -1)
	require.ErrorIs(t, err, bridge.ErrBlobTooLarge)

	c, err := cid.NewPrefixV1(cid.Raw, multihash.SHA2_256).Sum(data)
	require.NoError(t, err)
	_, _, err = env.Deps.Blobs.GetBlob(t.Context(), c)
	require.ErrorIs(t, err, spaces.ErrBlobNotFound)
}

func TestPutBlobStoresAndReferences(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	r := k.Records(space)
	data := []byte("%PDF-1.4")

	blob, err := r.PutBlob(t.Context(), "application/pdf", bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	require.Equal(t, int64(len(data)), blob.Size)
	_, got, err := env.Deps.Blobs.GetBlob(t.Context(), cid.Cid(blob.Ref))
	require.NoError(t, err)
	require.Equal(t, data, got)

	d := doc("With file", "")
	d.File = blob
	_, err = r.PutDocument(t.Context(), "d", d, bridge.Origin{})
	require.NoError(t, err)
}

func TestPutBlobFencedStoresNothing(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	env.CloseFence()
	data := []byte("secret")
	_, err := k.Records(space).PutBlob(t.Context(), "text/plain", bytes.NewReader(data), 6)
	require.ErrorIs(t, err, bridge.ErrFenced)
	c, err := cid.NewPrefixV1(cid.Raw, multihash.SHA2_256).Sum(data)
	require.NoError(t, err)
	_, _, err = env.Deps.Blobs.GetBlob(t.Context(), c)
	require.ErrorIs(t, err, spaces.ErrBlobNotFound)
}

func TestPutMovesItemDeleteFirst(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	a := createSpace(t, k, "a", memberPolicy())
	b := createSpace(t, k, "b", memberPolicy())
	key := bridge.DocumentKey(env.Conn.ID, "d")

	_, err := k.Records(a).PutDocument(t.Context(), "d", doc("T", "x"), bridge.Origin{})
	require.NoError(t, err)
	seen := len(env.Notifier.Writes)

	changed, err := k.Records(b).PutDocument(t.Context(), "d", doc("T", "x"), bridge.Origin{})
	require.NoError(t, err)
	require.True(t, changed, "the same content in a new space is a write")

	_, err = getRecord(t, env, a, bridge.DocumentCollection, key)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	_, err = getRecord(t, env, b, bridge.DocumentCollection, key)
	require.NoError(t, err)

	moved := env.Notifier.Writes[seen:]
	require.Len(t, moved, 2)
	require.Equal(t, a, moved[0].Space, "the delete is notified first")
	require.Equal(t, b, moved[1].Space)

	items, err := k.Items().Get(t.Context(), "d")
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, b, items[0].Space)
}

func TestPutIntoForeignSpace(t *testing.T) {
	env := bridgetest.NewEnv(t)
	other := env.NewConnection()
	foreign := createSpace(t, env.KitFor(other, env.Fence), "theirs", memberPolicy())
	k := env.Kit()

	_, err := k.Records(foreign).PutDocument(t.Context(), "d", doc("T", ""), bridge.Origin{})
	require.ErrorIs(t, err, bridge.ErrNotOwned)
	missing := habitat_syntax.ConstructSpaceURI(env.Group, bridgetest.ChannelType, "nope")
	_, err = k.Records(missing).PutDocument(t.Context(), "d", doc("T", ""), bridge.Origin{})
	require.ErrorIs(t, err, bridge.ErrNotOwned)
}

func TestFencedPutChangesNothing(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	_, err := k.Records(space).PutDocument(t.Context(), "old", doc("Old", ""), bridge.Origin{})
	require.NoError(t, err)
	before := env.Snapshot()
	notified := len(env.Notifier.Writes)
	env.CloseFence()

	_, err = k.Records(space).PutDocument(t.Context(), "d", doc("T", ""), bridge.Origin{})
	require.ErrorIs(t, err, bridge.ErrFenced)
	require.ErrorIs(t, k.Records(space).Delete(t.Context(), "old"), bridge.ErrFenced)
	require.Equal(t, before, env.Snapshot())
	require.Len(t, env.Notifier.Writes, notified)
}

func TestRecordsDeleteRemovesEveryCollection(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	r := k.Records(space)
	msg := habitat_api.NetworkHabitatBridgeMessage{Text: "hi", CreatedAt: "2026-12-01T10:00:00Z"}
	_, err := r.PutDocument(t.Context(), "x", doc("T", ""), bridge.Origin{})
	require.NoError(t, err)
	_, err = r.PutMessage(t.Context(), "x", msg, bridge.Origin{})
	require.NoError(t, err)
	_, err = r.PutDocument(t.Context(), "keep", doc("Keep", ""), bridge.Origin{})
	require.NoError(t, err)
	items, err := k.Items().Get(t.Context(), "x")
	require.NoError(t, err)
	require.Len(t, items, 2)

	require.NoError(t, r.Delete(t.Context(), "x"))
	for _, it := range items {
		_, err := getRecord(t, env, space, it.Collection, it.Rkey)
		require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	}
	items, err = k.Items().Get(t.Context(), "x")
	require.NoError(t, err)
	require.Empty(t, items)
	_, err = getRecord(t, env, space, bridge.DocumentCollection,
		bridge.DocumentKey(env.Conn.ID, "keep"))
	require.NoError(t, err)

	require.NoError(t, r.Delete(t.Context(), "never-existed"))
}

func TestPutAfterRecordLostRewrites(t *testing.T) {
	// A message edited so its createdAt changes moves to a new key; the old one goes.
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	r := k.Records(space)
	first := habitat_api.NetworkHabitatBridgeMessage{Text: "a", CreatedAt: "2026-12-01T10:00:00Z"}
	second := habitat_api.NetworkHabitatBridgeMessage{Text: "a", CreatedAt: "2026-12-01T10:00:05Z"}
	_, err := r.PutMessage(t.Context(), "m", first, bridge.Origin{})
	require.NoError(t, err)
	_, err = r.PutMessage(t.Context(), "m", second, bridge.Origin{})
	require.NoError(t, err)
	items, err := k.Items().Get(t.Context(), "m")
	require.NoError(t, err)
	require.Len(t, items, 1)
	oldKey := bridge.MessageKey(env.Conn.ID, "m", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	_, err = getRecord(t, env, space, bridge.MessageCollection, oldKey)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
}

func TestPutTruncatesTextThatInflatesInJSON(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	// Each "<" is six bytes in JSON: the JSON limit binds before the CBOR one.
	text := strings.Repeat("<", 900<<10)
	_, err := k.Records(space).PutDocument(t.Context(), "html", doc("Html", text), bridge.Origin{})
	require.NoError(t, err)
	rec, err := getRecord(t, env, space, bridge.DocumentCollection,
		bridge.DocumentKey(env.Conn.ID, "html"))
	require.NoError(t, err)
	require.Equal(t, true, rec.Value["truncated"])
}

func TestPutKeepsTheLongestPrefixOfTextThatInflatesInJSON(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	// 1 MiB of "<", six bytes each in JSON: 6 MiB, three times the JSON limit.
	text := strings.Repeat("<", 1<<20)
	_, err := k.Records(space).PutDocument(t.Context(), "html", doc("Html", text), bridge.Origin{})
	require.NoError(t, err)
	rec, err := getRecord(t, env, space, bridge.DocumentCollection,
		bridge.DocumentKey(env.Conn.ID, "html"))
	require.NoError(t, err)
	require.Equal(t, true, rec.Value["truncated"])
	stored, ok := rec.Value["text"].(string)
	require.True(t, ok)
	// The record without its text takes a few hundred bytes of the 2 MiB.
	require.Greater(t, len(stored), (2<<20)/6-200, "cut to fit, and no further")
	require.Less(t, len(stored), (2<<20)/6)
}

func TestPutCutsTextOnAGraphemeBoundary(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	// A family emoji is one grapheme of seven code points, 25 bytes: a cut
	// on a code point boundary would split it.
	const family = "\U0001F468\u200d\U0001F469\u200d\U0001F467\u200d\U0001F466"
	text := strings.Repeat(family+"<", (3<<20)/len(family))
	_, err := k.Records(space).PutDocument(t.Context(), "f", doc("F", text), bridge.Origin{})
	require.NoError(t, err)
	rec, err := getRecord(t, env, space, bridge.DocumentCollection,
		bridge.DocumentKey(env.Conn.ID, "f"))
	require.NoError(t, err)
	stored, ok := rec.Value["text"].(string)
	require.True(t, ok)
	require.NotEmpty(t, stored)
	require.True(t, strings.HasPrefix(text, stored))
	rest := strings.TrimPrefix(text, stored)
	require.True(t, strings.HasPrefix(rest, family) || strings.HasPrefix(rest, "<"),
		"the cut splits a grapheme: the rest starts %q", rest[:min(len(rest), 8)])
}

func TestPutBlobChecksTheFenceBeforeTheSize(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	env.CloseFence()
	data := bytes.Repeat([]byte{7}, spaces.MaxBlobBytes+1)
	_, err := k.Records(space).PutBlob(t.Context(), "application/pdf",
		bytes.NewReader(data), int64(len(data)))
	require.ErrorIs(t, err, bridge.ErrFenced, "a fenced run learns it is fenced, whatever it sends")
}

func TestPutBlobReturnsTheMimeTypeTheRecordCarries(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	mimeType := "application/" + strings.Repeat("x", 300)
	blob, err := k.Records(space).PutBlob(t.Context(), mimeType, strings.NewReader("data"), 4)
	require.NoError(t, err)
	require.Len(t, blob.MimeType, 255)
	require.True(t, strings.HasPrefix(mimeType, blob.MimeType))
}

func putMsg(
	t *testing.T, r *bridge.KitRecords, id, text, createdAt string,
) bool {
	t.Helper()
	changed, err := r.PutMessage(t.Context(), id, habitat_api.NetworkHabitatBridgeMessage{
		Text: text, CreatedAt: createdAt,
	}, bridge.Origin{})
	require.NoError(t, err)
	return changed
}

func messageKeyOf(t *testing.T, k *bridge.Kit, id string) syntax.RecordKey {
	t.Helper()
	items, err := k.Items().Get(t.Context(), id)
	require.NoError(t, err)
	require.Len(t, items, 1)
	return items[0].Rkey
}

func messageText(
	t *testing.T, env *bridgetest.Env, space habitat_syntax.SpaceURI, key syntax.RecordKey,
) string {
	t.Helper()
	rec, err := getRecord(t, env, space, bridge.MessageCollection, key)
	require.NoError(t, err)
	text, ok := rec.Value["text"].(string)
	require.True(t, ok)
	return text
}

func TestPutMessageCollidingKeys(t *testing.T) {
	t.Cleanup(bridge.ForceMessageClock(7))
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	r := k.Records(space)
	const at = "2026-12-01T10:00:00Z"
	require.True(t, putMsg(t, r, "a", "text a", at))
	require.True(t, putMsg(t, r, "b", "text b", at))

	keyA, keyB := messageKeyOf(t, k, "a"), messageKeyOf(t, k, "b")
	require.NotEqual(t, keyA, keyB)
	require.Equal(t, "text a", messageText(t, env, space, keyA))
	require.Equal(t, "text b", messageText(t, env, space, keyB))
	ta, err := syntax.ParseTID(string(keyA))
	require.NoError(t, err)
	tb, err := syntax.ParseTID(string(keyB))
	require.NoError(t, err)
	require.Less(t, tb.Time().Sub(ta.Time()), 10*time.Microsecond)

	// Putting them again, unchanged or edited, keeps each at its key.
	require.False(t, putMsg(t, r, "a", "text a", at))
	require.False(t, putMsg(t, r, "b", "text b", at))
	require.True(t, putMsg(t, r, "b", "text b edited", at))
	require.Equal(t, keyA, messageKeyOf(t, k, "a"))
	require.Equal(t, keyB, messageKeyOf(t, k, "b"))
	require.Equal(t, "text b edited", messageText(t, env, space, keyB))
	require.Equal(t, "text a", messageText(t, env, space, keyA))
}

func TestPutMessageKeyStableAcrossRuns(t *testing.T) {
	t.Cleanup(bridge.ForceMessageClock(7))
	env := bridgetest.NewEnv(t)
	space := createSpace(t, env.Kit(), "s", memberPolicy())
	const at = "2026-12-01T10:00:00Z"
	putMsg(t, env.Kit().Records(space), "a", "text a", at)
	putMsg(t, env.Kit().Records(space), "b", "text b", at)
	keyA, keyB := messageKeyOf(t, env.Kit(), "a"), messageKeyOf(t, env.Kit(), "b")

	// A later run, which meets b first, finds b where it was.
	k := env.Kit()
	r := k.Records(space)
	require.False(t, putMsg(t, r, "b", "text b", at))
	require.Equal(t, keyB, messageKeyOf(t, k, "b"))

	// Deleting a frees its key and leaves b alone.
	require.NoError(t, r.Delete(t.Context(), "a"))
	require.Equal(t, "text b", messageText(t, env, space, keyB))
	require.False(t, putMsg(t, r, "b", "text b", at))
	require.Equal(t, keyB, messageKeyOf(t, k, "b"))
	_, err := getRecord(t, env, space, bridge.MessageCollection, keyA)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)

	// A new colliding message takes the freed key.
	putMsg(t, r, "c", "text c", at)
	require.Equal(t, keyA, messageKeyOf(t, k, "c"))
	require.Equal(t, keyB, messageKeyOf(t, k, "b"))
}

func TestPutMessageKeyMovesWithCreatedAt(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	r := k.Records(space)
	putMsg(t, r, "m", "x", "2026-12-01T10:00:00Z")
	first := messageKeyOf(t, k, "m")
	putMsg(t, r, "m", "x", "2026-12-01T10:00:05Z")
	require.NotEqual(t, first, messageKeyOf(t, k, "m"))
	_, err := getRecord(t, env, space, bridge.MessageCollection, first)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	items, err := k.Items().Get(t.Context(), "m")
	require.NoError(t, err)
	require.Len(t, items, 1)
}

func TestPutMessageWindowFull(t *testing.T) {
	t.Cleanup(bridge.ForceMessageClock(7))
	t.Cleanup(bridge.ForceMessageKeyTries(2))
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	r := k.Records(space)
	const at = "2026-12-01T10:00:00Z"
	putMsg(t, r, "a", "text a", at)
	putMsg(t, r, "b", "text b", at)
	_, err := r.PutMessage(t.Context(), "c", habitat_api.NetworkHabitatBridgeMessage{
		Text: "text c", CreatedAt: at,
	}, bridge.Origin{})
	require.Error(t, err)
	require.False(t, errors.Is(err, bridge.ErrFenced) || errors.Is(err, bridge.ErrNotOwned))
	items, err := k.Items().Get(t.Context(), "c")
	require.NoError(t, err)
	require.Empty(t, items)
	require.Equal(t, "text a", messageText(t, env, space, messageKeyOf(t, k, "a")))
	require.Equal(t, "text b", messageText(t, env, space, messageKeyOf(t, k, "b")))
}

// Two jobs of one connection put colliding messages at once; on Postgres the
// repo lock makes them choose different keys. SQLite has one writer, so there
// is nothing to race.
func TestPutMessageConcurrentCollidingKeys(t *testing.T) {
	t.Cleanup(bridge.ForceMessageClock(7))
	env := bridgetest.NewEnv(t)
	if env.Deps.DB.Name() != "postgres" {
		t.Skip("concurrent key choice is observable on Postgres only")
	}
	k1 := env.KitFor(env.Conn, &bridgetest.Fence{})
	k2 := env.KitFor(env.Conn, &bridgetest.Fence{})
	space := createSpace(t, k1, "s", memberPolicy())
	r1, r2 := k1.Records(space), k2.Records(space)
	for round := range 50 {
		at := time.Date(2026, 12, 1, 10, 0, round, 0, time.UTC).Format(time.RFC3339)
		a, b := fmt.Sprintf("a%d", round), fmt.Sprintf("b%d", round)
		start := make(chan struct{})
		errs := make(chan error, 2)
		for _, c := range []struct {
			r  *bridge.KitRecords
			id string
		}{{r1, a}, {r2, b}} {
			go func() {
				<-start
				_, err := c.r.PutMessage(t.Context(), c.id, habitat_api.NetworkHabitatBridgeMessage{
					Text: "text " + c.id, CreatedAt: at,
				}, bridge.Origin{})
				errs <- err
			}()
		}
		close(start)
		require.NoError(t, <-errs)
		require.NoError(t, <-errs)
		keyA, keyB := messageKeyOf(t, k1, a), messageKeyOf(t, k1, b)
		require.NotEqual(t, keyA, keyB)
		ta, err := syntax.ParseTID(string(keyA))
		require.NoError(t, err)
		tb, err := syntax.ParseTID(string(keyB))
		require.NoError(t, err)
		require.Less(t, (ta.Time().Sub(tb.Time())).Abs(), 10*time.Microsecond)
		require.Equal(t, "text "+a, messageText(t, env, space, keyA))
		require.Equal(t, "text "+b, messageText(t, env, space, keyB))
	}
}

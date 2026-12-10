package usersession

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	var found []*http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName {
			found = append(found, c)
		}
	}
	require.Len(t, found, 1)
	return found[0]
}

func requestWith(c *http.Cookie) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	if c != nil {
		r.AddCookie(c)
	}
	return r
}

func start(
	t *testing.T,
	m *Manager,
	r *http.Request,
	did string,
) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	require.NoError(t, m.Start(t.Context(), rec, r, syntax.DID(did)))
	return sessionCookie(t, rec)
}

func TestStartSetsCookie(t *testing.T) {
	m := New(keyval_testutil.New(t))
	c := start(t, m, requestWith(nil), "did:plc:alice")

	require.True(t, c.HttpOnly)
	require.True(t, c.Secure)
	require.Equal(t, http.SameSiteLaxMode, c.SameSite)
	require.Equal(t, "/", c.Path)
	require.Empty(t, c.Domain)
	require.Equal(t, 2592000, c.MaxAge)
	require.GreaterOrEqual(t, len(c.Value), 22)
}

func TestReadRoundTrip(t *testing.T) {
	m := New(keyval_testutil.New(t))
	c := start(t, m, requestWith(nil), "did:plc:alice")

	s, ok, err := m.Read(t.Context(), httptest.NewRecorder(), requestWith(c))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, syntax.DID("did:plc:alice"), s.DID)
}

func TestReadWithoutCookie(t *testing.T) {
	m := New(keyval_testutil.New(t))
	rec := httptest.NewRecorder()

	_, ok, err := m.Read(t.Context(), rec, requestWith(nil))
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, rec.Result().Header.Values("Set-Cookie"))
}

func TestReadUnknownIDClearsCookie(t *testing.T) {
	m := New(keyval_testutil.New(t))
	rec := httptest.NewRecorder()

	_, ok, err := m.Read(
		t.Context(), rec, requestWith(&http.Cookie{Name: CookieName, Value: "nope"}),
	)
	require.NoError(t, err)
	require.False(t, ok)
	require.Less(t, sessionCookie(t, rec).MaxAge, 0)
}

func TestEndDeletesRecord(t *testing.T) {
	m := New(keyval_testutil.New(t))
	c := start(t, m, requestWith(nil), "did:plc:alice")

	rec := httptest.NewRecorder()
	require.NoError(t, m.End(t.Context(), rec, requestWith(c)))
	require.Less(t, sessionCookie(t, rec).MaxAge, 0)

	_, ok, err := m.Read(t.Context(), httptest.NewRecorder(), requestWith(c))
	require.NoError(t, err)
	require.False(t, ok)

	require.NoError(t, m.End(t.Context(), httptest.NewRecorder(), requestWith(nil)))
}

func TestStartReplacesExistingSession(t *testing.T) {
	m := New(keyval_testutil.New(t))
	alice := start(t, m, requestWith(nil), "did:plc:alice")
	bob := start(t, m, requestWith(alice), "did:plc:bob")

	_, ok, err := m.Read(t.Context(), httptest.NewRecorder(), requestWith(alice))
	require.NoError(t, err)
	require.False(t, ok)

	s, ok, err := m.Read(t.Context(), httptest.NewRecorder(), requestWith(bob))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, syntax.DID("did:plc:bob"), s.DID)
}

func TestExpiredRecordReadsAsAbsent(t *testing.T) {
	kv := keyval_testutil.New(t)
	m := New(kv)
	c := start(t, m, requestWith(nil), "did:plc:alice")

	require.NoError(t, kv.Put(
		t.Context(), c.Value, Session{DID: "did:plc:alice"}, -time.Second,
	))

	_, ok, err := m.Read(t.Context(), httptest.NewRecorder(), requestWith(c))
	require.NoError(t, err)
	require.False(t, ok)
}

// recordingStore captures the ttl of the last Put.
type recordingStore struct {
	keyval.Store
	ttl time.Duration
}

func (s *recordingStore) Put(
	ctx context.Context,
	key string,
	value any,
	ttl time.Duration,
) error {
	s.ttl = ttl
	return s.Store.Put(ctx, key, value, ttl)
}

func TestRecordLifetime(t *testing.T) {
	kv := &recordingStore{Store: keyval_testutil.New(t)}
	m := New(kv)
	start(t, m, requestWith(nil), "did:plc:alice")

	require.Equal(t, Lifetime, kv.ttl)
}

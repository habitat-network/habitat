package credentials_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/db"
)

func TestDenialRecordedSynchronously(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, alice, "fake.example") // no membership: not_member
	_, err := s.Authorize(t.Context(), use(orgA, id, credentials.ConsumerMCPGateway),
		credentials.ActionProxy)
	require.ErrorIs(t, err, credentials.ErrDenied)
	// No Flush: a denial of an internal consumer is already written.
	evs, err := s.ListEvents(t.Context(), orgA, id, 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, "denied", evs[0].Outcome)
	require.Equal(t, alice, evs[0].Actor)
}

func TestInternalProxyEventsBuffered(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake.example")
	ev := credentials.Event{
		Org: orgA, Connection: id, Consumer: credentials.ConsumerMCPGateway,
		Action: "proxy", Outcome: "ok", Method: "GET", Host: "api.example.com", Path: "/v1",
	}
	s.Record(t.Context(), ev)
	evs, err := s.ListEvents(t.Context(), orgA, id, 10, time.Time{})
	require.NoError(t, err)
	require.Empty(t, evs)

	// External consumers are written at once.
	ext := ev
	ext.Consumer = "app:x"
	s.Record(t.Context(), ext)
	evs, err = s.ListEvents(t.Context(), orgA, id, 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)

	require.NoError(t, s.Flush(t.Context()))
	evs, err = s.ListEvents(t.Context(), orgA, id, 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 2)
}

func TestCloseFlushes(t *testing.T) {
	s, _, _ := newStore(t)
	s.Record(t.Context(), credentials.Event{
		Org: orgA, Consumer: credentials.ConsumerLLMGateway, Action: "proxy", Outcome: "ok",
	})
	require.NoError(t, s.Close())
	evs, err := s.ListEvents(t.Context(), orgA, "", 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.NoError(t, s.Close(), "Close is idempotent")
}

func TestBufferFlushesAtSize(t *testing.T) {
	s, _, _ := newStore(t)
	for range 100 {
		s.Record(t.Context(), credentials.Event{
			Org: orgA, Consumer: credentials.ConsumerLLMGateway, Action: "proxy", Outcome: "ok",
		})
	}
	evs, err := s.ListEvents(t.Context(), orgA, "", 1000, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 100)
}

func TestEventPathHasNoQuery(t *testing.T) {
	s, _, _ := newStore(t)
	s.Record(t.Context(), credentials.Event{
		Org: orgA, Consumer: "app:x", Action: "proxy", Outcome: "ok",
		Path: "/v1/items?api_key=secret#frag",
	})
	evs, err := s.ListEvents(t.Context(), orgA, "", 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, "/v1/items", evs[0].Path)
}

func TestListEventsScopedAndOrdered(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s, _, _ := newStore(t, credentials.WithClock(func() time.Time { return now }))
	rec := func(org credentials.Event) { s.Record(t.Context(), org) }
	for _, d := range []string{"a", "b", "c"} {
		now = now.Add(time.Minute)
		rec(
			credentials.Event{
				Org:        orgA,
				Connection: "c1",
				Action:     "grant",
				Outcome:    "ok",
				Detail:     d,
			},
		)
	}
	now = now.Add(time.Minute)
	rec(credentials.Event{Org: orgA, Connection: "c2", Action: "grant", Outcome: "ok", Detail: "d"})
	rec(
		credentials.Event{
			Org:        orgB,
			Connection: "c1",
			Action:     "grant",
			Outcome:    "ok",
			Detail:     "other",
		},
	)

	all, err := s.ListEvents(t.Context(), orgA, "", 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, all, 4)
	one, err := s.ListEvents(t.Context(), orgA, "c1", 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, one, 3)
	require.Equal(t, "c", one[0].Detail)
	require.Equal(t, "a", one[2].Detail)

	page, err := s.ListEvents(t.Context(), orgA, "c1", 1, one[0].At)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, "b", page[0].Detail)
}

func TestPruneEvents(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s, _, _ := newStore(t, credentials.WithClock(func() time.Time { return now }))
	s.Record(
		t.Context(),
		credentials.Event{Org: orgA, Action: "grant", Outcome: "ok", Detail: "old"},
	)
	now = now.Add(100 * 24 * time.Hour)
	s.Record(
		t.Context(),
		credentials.Event{Org: orgA, Action: "grant", Outcome: "ok", Detail: "new"},
	)
	now = now.Add(time.Minute)

	n, err := s.PruneEvents(t.Context(), 90*24*time.Hour)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	evs, err := s.ListEvents(t.Context(), orgA, "", 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, "new", evs[0].Detail)
}

// Fields a caller or source controls are made storable: valid UTF-8, no NUL,
// and within their column sizes, which Postgres enforces.
func TestRecordSanitizesFields(t *testing.T) {
	s, _, _ := newStore(t)
	s.Record(t.Context(), credentials.Event{
		Org: orgA, Connection: credentials.ConnectionID(strings.Repeat("c", 50)),
		Consumer: "app:x", Action: "proxy", Outcome: "ok",
		Method: strings.Repeat("M", 40), Host: "api.example.com",
		Path: "/a\x00b\xffc", Detail: strings.Repeat("é", 3000),
	})
	evs, err := s.ListEvents(t.Context(), orgA, "", 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	ev := evs[0]
	require.Len(t, string(ev.Connection), 36)
	require.Len(t, ev.Method, 16)
	require.Equal(t, "/ab\uFFFDc", ev.Path)
	require.LessOrEqual(t, len(ev.Detail), 2048)
	require.True(t, utf8.ValidString(ev.Detail))
}

func TestRecordAfterCloseWritesDirectly(t *testing.T) {
	s, _, _ := newStore(t)
	require.NoError(t, s.Close())
	s.Record(t.Context(), credentials.Event{
		Org: orgA, Consumer: credentials.ConsumerLLMGateway, Action: "proxy", Outcome: "ok",
	})
	evs, err := s.ListEvents(t.Context(), orgA, "", 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
}

// While writes fail, the buffer keeps at most 10,000 events, dropping the
// oldest.
func TestEventBufferCapped(t *testing.T) {
	s, gdb, _ := newStore(t)
	require.NoError(t, gdb.Exec("DROP TABLE credential_events").Error)
	for i := range 10_050 {
		s.Record(t.Context(), credentials.Event{
			Org: orgA, Consumer: credentials.ConsumerLLMGateway, Action: "proxy", Outcome: "ok",
			Path: fmt.Sprintf("/%d", i),
		})
	}
	require.Error(t, s.Flush(t.Context()))
	require.NoError(t, db.Migrate(t.Context(), gdb, nil, credentials.Models()))
	require.NoError(t, s.Flush(t.Context()))
	var n int64
	require.NoError(t, gdb.Table("credential_events").Count(&n).Error)
	require.EqualValues(t, 10_000, n)
	var oldest int64
	require.NoError(t, gdb.Table("credential_events").Where("path = ?", "/49").Count(&oldest).Error)
	require.Zero(t, oldest)
}

func TestRecordBuffersAnInternalConsumersVerifiedWebhook(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake.example")
	ev := credentials.Event{
		Org: orgA, Connection: id, Consumer: credentials.ConsumerMCPGateway,
		Action: "verify", Outcome: "ok",
	}
	s.Record(t.Context(), ev)
	evs, err := s.ListEvents(t.Context(), orgA, id, 10, time.Time{})
	require.NoError(t, err)
	require.Empty(t, evs, "a verified webhook waits for the flush")

	denied := ev
	denied.Outcome = "denied"
	s.Record(t.Context(), denied)
	evs, err = s.ListEvents(t.Context(), orgA, id, 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1, "a denied verify is written at once")
	require.Equal(t, "denied", evs[0].Outcome)

	require.NoError(t, s.Flush(t.Context()))
	evs, err = s.ListEvents(t.Context(), orgA, id, 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 2)
}

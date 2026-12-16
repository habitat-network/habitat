package credentials_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

func TestDenialRecordedSynchronously(t *testing.T) {
	s, _, _ := newStore(t)
	id := newConn(t, s, orgA, "", "fake")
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
	id := newConn(t, s, orgA, "", "fake")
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

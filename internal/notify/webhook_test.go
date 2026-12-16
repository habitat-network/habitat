package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	space = habitat_syntax.SpaceURI("at:space/did:plc:org/network.habitat.group/s1")
	repo  = syntax.DID("did:plc:alice")
)

type webhookDelivery struct {
	Space  string
	Token  string
	Update map[string]any
}

// webhookReceiver collects the notifySpaceUpdate bodies posted to it. Each
// request is answered with the next of statuses, then 200.
func webhookReceiver(t *testing.T, statuses ...int) (*httptest.Server, <-chan webhookDelivery) {
	t.Helper()
	got := make(chan webhookDelivery, 8)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/xrpc/com.atproto.space.notifySpaceUpdate", r.URL.Path)
		require.Empty(t, r.Header.Get("Authorization"))
		var d webhookDelivery
		require.NoError(t, json.NewDecoder(r.Body).Decode(&d))
		got <- d
		if n := int(calls.Add(1)); n <= len(statuses) {
			w.WriteHeader(statuses[n-1])
		}
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

type setup struct {
	db    *gorm.DB
	store Store
	queue *jobs.Queue
	d     *Deliverer
	// events is the dispatcher d listens on.
	events *spaceevents.Dispatcher
}

// newSetup returns a Deliverer whose deliveries a running queue works with a
// Sender reaching srv.
func newSetup(t *testing.T, srv *httptest.Server) *setup {
	t.Helper()
	db := testutil.NewDB(t, Models())
	require.NoError(t, jobs.Migrate(t.Context(), db))
	s, err := NewStore(db)
	require.NoError(t, err)
	q, err := jobs.New(db, jobs.WithPollInterval(200*time.Millisecond))
	require.NoError(t, err)
	jobs.AddWorker(q, NewSender(s, WithWebhookClient(srv.Client())))
	// The Deliverer listens as it does in pear, for the tests that emit.
	d := NewNotifier(s, q)
	events := spaceevents.New(q)
	d.Listen(events)

	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- q.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-done, context.Canceled)
	})
	return &setup{db: db, store: s, queue: q, d: d, events: events}
}

func receive(t *testing.T, got <-chan webhookDelivery) webhookDelivery {
	t.Helper()
	select {
	case d := <-got:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("no notification delivered")
		return webhookDelivery{}
	}
}

func TestNotifierDeliversWriteAndRemovalToWebhooks(t *testing.T) {
	srv, got := webhookReceiver(t)
	s := newSetup(t, srv)
	require.NoError(t, s.store.RegisterWebhook(
		t.Context(), space, srv.URL, "tok", time.Now().Add(time.Hour),
	))

	require.NoError(t, s.d.recordsWritten(t.Context(), spaceevents.RecordsWritten{
		Space: space, Repo: repo, Rev: "3lrev", Hash: []byte{1},
		SpaceRev: "3lspacerev2", PrevSpaceRev: "3lspacerev1",
	}))
	w := receive(t, got)
	require.Equal(t, space.AtSpace().String(), w.Space)
	require.Equal(t, "tok", w.Token)
	require.Equal(t, "com.atproto.space.defs#repoWrite", w.Update["$type"])
	require.Equal(t, repo.String(), w.Update["repo"])
	require.Equal(t, "3lspacerev2", w.Update["spaceRev"])

	require.NoError(t, s.d.writerRemoved(t.Context(), spaceevents.WriterRemoved{
		Space: space, Repo: repo, SpaceRev: "3lspacerev3", PrevSpaceRev: "3lspacerev2",
	}))
	r := receive(t, got)
	require.Equal(t, "com.atproto.space.defs#repoRemoved", r.Update["$type"])
	require.Equal(t, "3lspacerev2", r.Update["prevSpaceRev"])

	// The token identifies the registration to its endpoint, so it stays out
	// of the job queue.
	listed, err := s.queue.Client().JobList(t.Context(), river.NewJobListParams())
	require.NoError(t, err)
	require.NotEmpty(t, listed.Jobs)
	for _, job := range listed.Jobs {
		require.NotContains(t, string(job.EncodedArgs), `"tok"`)
	}
}

// The Deliverer hears of changes as a listener: an event emitted in a
// committed transaction reaches the registered endpoints, and only the
// events a syncer follows do.
func TestNotifierListensForSpaceEvents(t *testing.T) {
	srv, got := webhookReceiver(t)
	s := newSetup(t, srv)
	require.NoError(t, s.store.RegisterWebhook(
		t.Context(), space, srv.URL, "tok", time.Now().Add(time.Hour),
	))
	clock := syntax.NewTIDClock(0)
	rev, spaceRev, prevSpaceRev := clock.Next(), clock.Next(), clock.Next()

	require.NoError(t, s.db.Transaction(func(tx *gorm.DB) error {
		// Neither a write to a space hosted elsewhere nor a report that
		// moved nothing is a syncer's to follow.
		if err := s.events.RecordsWritten.Emit(t.Context(), tx, spaceevents.RecordsWritten{
			Space: space, Repo: repo, Rev: rev, AuthorityElsewhere: true,
		}); err != nil {
			return err
		}
		if err := s.events.RemoteWriteReported.Emit(
			t.Context(), tx, spaceevents.RemoteWriteReported{Space: space, Repo: repo, Rev: rev},
		); err != nil {
			return err
		}
		return s.events.RemoteWriteReported.Emit(t.Context(), tx, spaceevents.RemoteWriteReported{
			Space: space, Repo: repo, Rev: rev, Hash: []byte{1}, Advanced: true,
			SpaceRev: spaceRev, PrevSpaceRev: prevSpaceRev,
		})
	}))
	w := receive(t, got)
	require.Equal(t, "com.atproto.space.defs#repoWrite", w.Update["$type"])
	require.Equal(t, spaceRev.String(), w.Update["spaceRev"])

	require.NoError(t, s.db.Transaction(func(tx *gorm.DB) error {
		return s.events.SpaceDeleted.Emit(t.Context(), tx, spaceevents.SpaceDeleted{Space: space})
	}))
	require.Equal(t,
		"com.atproto.space.notifySpaceUpdate#spaceDeleted", receive(t, got).Update["$type"],
		"the deletion is the next thing delivered: the other two events delivered nothing")
}

func TestNotifierRetriesAFailedDelivery(t *testing.T) {
	srv, got := webhookReceiver(t, http.StatusServiceUnavailable)
	s := newSetup(t, srv)
	require.NoError(t, s.store.RegisterWebhook(
		t.Context(), space, srv.URL, "tok", time.Now().Add(time.Hour),
	))

	require.NoError(t, s.d.recordsWritten(t.Context(), spaceevents.RecordsWritten{
		Space: space, Repo: repo, Rev: "3lrev", Hash: []byte{1},
		SpaceRev: "3lspacerev2", PrevSpaceRev: "3lspacerev1",
	}))
	first, second := receive(t, got), receive(t, got)
	require.Equal(t, first, second, "the same update, delivered again")
}

func TestNotifierDropsARejectedDelivery(t *testing.T) {
	srv, got := webhookReceiver(t, http.StatusForbidden)
	s := newSetup(t, srv)
	require.NoError(t, s.store.RegisterWebhook(
		t.Context(), space, srv.URL, "tok", time.Now().Add(time.Hour),
	))

	require.NoError(t, s.d.recordsWritten(t.Context(), spaceevents.RecordsWritten{
		Space: space, Repo: repo, Rev: "3lrev", Hash: []byte{1},
		SpaceRev: "3lspacerev2", PrevSpaceRev: "3lspacerev1",
	}))
	receive(t, got)
	require.Eventually(t, func() bool {
		listed, err := s.queue.Client().JobList(t.Context(), river.NewJobListParams().
			States(rivertype.JobStateCancelled))
		return err == nil && len(listed.Jobs) == 1
	}, 10*time.Second, 50*time.Millisecond, "a refusal is final")
}

func TestNotifierSendsRegistrationExpiredOnceAfterExpiry(t *testing.T) {
	srv, got := webhookReceiver(t)
	s := newSetup(t, srv)
	now := time.Now()
	require.NoError(t, s.store.RegisterWebhook(
		t.Context(), space, srv.URL, "tok", now.Add(-time.Minute),
	))
	s.d.now = func() time.Time { return now }

	require.NoError(t, s.d.recordsWritten(t.Context(), spaceevents.RecordsWritten{
		Space: space, Repo: repo, Rev: "3lrev", Hash: nil,
		SpaceRev: "3lspacerev2", PrevSpaceRev: "3lspacerev1",
	}))
	require.Equal(t,
		"com.atproto.space.notifySpaceUpdate#registrationExpired", receive(t, got).Update["$type"])

	// The notice is recorded after delivery; wait for it, then expect silence.
	require.Eventually(t, func() bool {
		hooks, err := s.store.ListWebhooks(t.Context(), space)
		return err == nil && len(hooks) == 1 && hooks[0].ExpiryNotified
	}, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, s.d.recordsWritten(t.Context(), spaceevents.RecordsWritten{
		Space: space, Repo: repo, Rev: "3lrev2", Hash: nil,
		SpaceRev: "3lspacerev3", PrevSpaceRev: "3lspacerev2",
	}))
	listed, err := s.queue.Client().JobList(t.Context(), river.NewJobListParams())
	require.NoError(t, err)
	require.Len(t, listed.Jobs, 1, "nothing more is queued for the lapsed registration")
}

func TestNotifierDeletionReachesLapsedWebhooks(t *testing.T) {
	srv, got := webhookReceiver(t)
	s := newSetup(t, srv)
	require.NoError(t, s.store.RegisterWebhook(
		t.Context(), space, srv.URL, "tok", time.Now().Add(-time.Hour),
	))

	require.NoError(t,
		s.d.spaceDeleted(t.Context(), spaceevents.SpaceDeleted{Space: space}))
	require.Equal(t,
		"com.atproto.space.notifySpaceUpdate#spaceDeleted", receive(t, got).Update["$type"])
}

func TestSenderSkipsAnUnregisteredEndpoint(t *testing.T) {
	srv, got := webhookReceiver(t)
	s := newSetup(t, srv)
	sender := NewSender(s.store, WithWebhookClient(srv.Client()))
	require.NoError(t, sender.Work(t.Context(), &river.Job[DeliveryArgs]{
		Args: DeliveryArgs{
			Space: space, Endpoint: srv.URL, TokenHash: tokenHash("gone"),
			Update: json.RawMessage(`{"$type":"com.atproto.space.notifySpaceUpdate#spaceDeleted"}`),
		},
	}))
	require.Empty(t, got)
}

func TestConfirmRegistrationRequiresEchoedChallenge(t *testing.T) {
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Challenge string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		require.NoError(t, json.NewEncoder(w).Encode(map[string]string{"challenge": in.Challenge}))
	}))
	t.Cleanup(echo.Close)
	require.NoError(t, ConfirmRegistration(t.Context(), echo.Client(), space, echo.URL, "tok"))

	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		require.NoError(t, json.NewEncoder(w).Encode(map[string]string{"challenge": "nope"}))
	}))
	t.Cleanup(wrong.Close)
	require.ErrorIs(t,
		ConfirmRegistration(t.Context(), wrong.Client(), space, wrong.URL, "tok"),
		ErrRegistrationNotConfirmed)
}

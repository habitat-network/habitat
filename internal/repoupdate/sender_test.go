package repoupdate_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/repoupdate"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	authority = syntax.DID("did:plc:authority")
	group     = syntax.DID("did:plc:group")
)

var inbox = habitat_syntax.ConstructSpaceURI(authority, "org.atgrp.inbox", "self")

// keyring is the keys of the accounts hosted here.
type keyring map[syntax.DID]atcrypto.PrivateKey

func (k keyring) PrivateKeyForDID(_ context.Context, did syntax.DID) (atcrypto.PrivateKey, error) {
	key, ok := k[did]
	if !ok {
		return nil, identity.ErrDIDNotFound
	}
	return key, nil
}

// authorityHost is a space host that records the notifications it gets.
type authorityHost struct {
	server *httptest.Server
	status int
	body   string

	mu    sync.Mutex
	calls []call
}

type call struct {
	path  string
	auth  string
	input comatproto.ComAtprotoSpaceNotifyRepoUpdateInput
}

func newAuthorityHost(t *testing.T, status int) *authorityHost {
	t.Helper()
	h := &authorityHost{status: status}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var input comatproto.ComAtprotoSpaceNotifyRepoUpdateInput
		require.NoError(t, json.Unmarshal(body, &input))
		h.mu.Lock()
		h.calls = append(h.calls, call{r.URL.Path, r.Header.Get("Authorization"), input})
		h.mu.Unlock()
		w.WriteHeader(h.status)
		_, _ = io.WriteString(w, h.body)
	}))
	t.Cleanup(h.server.Close)
	return h
}

func (h *authorityHost) received() []call {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]call(nil), h.calls...)
}

type setup struct {
	store  *spaces.Store
	queued *spaces_testutil.RepoUpdateLog
	sender *repoupdate.Sender
	host   *authorityHost
	key    atcrypto.PrivateKey
}

// newSetup returns a store whose writes to inbox, as group, are logged
// rather than queued, so a test can work their jobs itself. hosted says
// whether this server holds group's key.
func newSetup(t *testing.T, status int, hosted bool, opts ...spaces_testutil.Option) *setup {
	t.Helper()
	host := newAuthorityHost(t, status)
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)

	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: authority,
		Services: map[string]identity.ServiceEndpoint{
			"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: host.server.URL},
		},
	})
	keys := keyring{}
	if hosted {
		keys[group] = key
	}
	queued := &spaces_testutil.RepoUpdateLog{}
	store := spaces_testutil.NewTestStore(
		t,
		append([]spaces_testutil.Option{spaces_testutil.WithListener(queued.Listen)}, opts...)...,
	)
	return &setup{
		store:  store,
		queued: queued,
		sender: repoupdate.New(store, dir, keys, host.server.Client()),
		host:   host,
		key:    key,
	}
}

// write writes a record to inbox as group and returns the job it queued.
func (s *setup) write(t *testing.T) *river.Job[repoupdate.Args] {
	t.Helper()
	_, err := s.store.ApplyWrites(t.Context(), inbox, group, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "org.atgrp.invite",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.NoError(t, err)
	queued := s.queued.Updates()
	last := queued[len(queued)-1]
	return &river.Job[repoupdate.Args]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   repoupdate.Args{Space: last.Space, Repo: last.Repo, Rev: last.Rev},
	}
}

func cancelled(err error) bool {
	var cancel *rivertype.JobCancelError
	return errors.As(err, &cancel)
}

func TestSenderDeliversRepoUpdateToTheAuthority(t *testing.T) {
	s := newSetup(t, http.StatusOK, true)
	job := s.write(t)
	commit, err := s.store.RepoHeadCommit(t.Context(), inbox, group)
	require.NoError(t, err)

	require.NoError(t, s.sender.Work(t.Context(), job))

	calls := s.host.received()
	require.Len(t, calls, 1)
	require.Equal(t, "/xrpc/com.atproto.space.notifyRepoUpdate", calls[0].path)
	require.Equal(t, inbox.AtSpace().String(), calls[0].input.Space)
	require.Equal(t, group.String(), calls[0].input.Repo)
	require.Equal(t, commit.Rev, calls[0].input.RepoRev)
	require.Equal(t, commit.Data, []byte(calls[0].input.Data))

	claims := jwt.MapClaims{}
	token := calls[0].auth[len("Bearer "):]
	_, err = jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) {
		return s.key.PublicKey()
	})
	require.NoError(t, err, "signed by the repo's own key")
	require.Equal(t, group.String(), claims["iss"])
	require.Equal(t, authority.String()+"#atproto_pds", claims["aud"])
	require.Equal(t, "com.atproto.space.notifyRepoUpdate", claims["lxm"])
}

func TestSenderSkipsASupersededUpdate(t *testing.T) {
	s := newSetup(t, http.StatusOK, true)
	older := s.write(t)
	newer := s.write(t)

	require.NoError(t, s.sender.Work(t.Context(), older))
	require.Empty(t, s.host.received(), "the newer write's job sends the newer head")

	require.NoError(t, s.sender.Work(t.Context(), newer))
	calls := s.host.received()
	require.Len(t, calls, 1)
	require.Equal(t, newer.Args.Rev.String(), calls[0].input.RepoRev)
}

func TestSenderRetriesWhenTheAuthorityFails(t *testing.T) {
	s := newSetup(t, http.StatusServiceUnavailable, true)
	err := s.sender.Work(t.Context(), s.write(t))
	require.Error(t, err)
	require.False(t, cancelled(err), "a failing authority is tried again")
	require.Len(t, s.host.received(), 1)
}

func TestSenderRetriesWhenTheSpaceDoesNotExistYet(t *testing.T) {
	// An inbox is created when its member first signs in, which can be after
	// a group has written an invite into it.
	s := newSetup(t, http.StatusBadRequest, true)
	s.host.body = `{"error":"SpaceNotFound","message":"Space not found"}`
	err := s.sender.Work(t.Context(), s.write(t))
	require.Error(t, err)
	require.False(t, cancelled(err))
}

func TestSenderDropsAnUpdateTheAuthorityRejects(t *testing.T) {
	s := newSetup(t, http.StatusForbidden, true)
	err := s.sender.Work(t.Context(), s.write(t))
	require.True(t, cancelled(err), "a rejection is final")
	require.Len(t, s.host.received(), 1)
}

func TestSenderDropsAnUpdateItCannotSign(t *testing.T) {
	s := newSetup(t, http.StatusOK, false)
	err := s.sender.Work(t.Context(), s.write(t))
	require.True(t, cancelled(err))
	require.Empty(t, s.host.received(), "no key for the repo, so nothing is sent")
}

func TestSenderBacksOffExponentially(t *testing.T) {
	s := newSetup(t, http.StatusOK, true)
	retryIn := func(attempt int) time.Duration {
		at := s.sender.NextRetry(&river.Job[repoupdate.Args]{
			JobRow: &rivertype.JobRow{Attempt: attempt},
		})
		return time.Until(at).Round(time.Second)
	}
	require.Equal(t, 15*time.Second, retryIn(1))
	require.Equal(t, 60*time.Second, retryIn(3))
}

// TestQueueSendsCommittedWrites runs the jobs through River: a write to a
// space hosted elsewhere reaches its authority.
func TestQueueSendsCommittedWrites(t *testing.T) {
	db := db_testutil.NewDB(t, spaces.Models())
	require.NoError(t, jobs.Migrate(t.Context(), db))
	q, err := jobs.New(db, jobs.WithPollInterval(200*time.Millisecond))
	require.NoError(t, err)

	host := newAuthorityHost(t, http.StatusOK)
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: authority,
		Services: map[string]identity.ServiceEndpoint{
			"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: host.server.URL},
		},
	})
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	events := spaceevents.New(q)
	repoupdate.NewQueue(q).Listen(events)
	store := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(db),
		spaces_testutil.WithEvents(events),
	)
	jobs.AddWorker(q, repoupdate.New(store, dir, keyring{group: key}, host.server.Client()))

	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- q.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-done, context.Canceled)
	})

	_, err = store.ApplyWrites(t.Context(), inbox, group, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "org.atgrp.invite",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.NoError(t, err)
	commit, err := store.RepoHeadCommit(t.Context(), inbox, group)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return len(host.received()) == 1 },
		10*time.Second, 50*time.Millisecond)
	require.Equal(t, commit.Rev, host.received()[0].input.RepoRev)
}

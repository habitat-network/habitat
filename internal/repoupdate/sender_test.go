package repoupdate_test

import (
	"context"
	"encoding/json"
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
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/repoupdate"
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
	sender *repoupdate.Sender
	host   *authorityHost
	key    atcrypto.PrivateKey
	now    time.Time
}

func newSetup(t *testing.T, status int, hosted bool) *setup {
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
	s := &setup{store: spaces_testutil.NewTestStore(t), host: host, key: key}
	s.sender = repoupdate.New(s.store, dir, keys, host.server.Client(),
		repoupdate.WithClock(func() time.Time { return s.now }))
	return s
}

func (s *setup) write(t *testing.T) {
	t.Helper()
	_, err := s.store.ApplyRemoteWrites(t.Context(), inbox, group, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "org.atgrp.invite",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.NoError(t, err)
	s.now = time.Now()
}

func (s *setup) pending(t *testing.T, at time.Time) []spaces.RepoUpdate {
	t.Helper()
	due, err := s.store.ClaimRepoUpdates(t.Context(), at, 10)
	require.NoError(t, err)
	return due
}

func TestSenderDeliversRepoUpdateToTheAuthority(t *testing.T) {
	s := newSetup(t, http.StatusOK, true)
	s.write(t)
	commit, err := s.store.RepoHeadCommit(t.Context(), inbox, group)
	require.NoError(t, err)

	require.NoError(t, s.sender.SendDue(t.Context()))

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

	require.Empty(t, s.pending(t, s.now.Add(48*time.Hour)), "delivered updates are done")
}

func TestSenderRetriesWhenTheAuthorityFails(t *testing.T) {
	s := newSetup(t, http.StatusServiceUnavailable, true)
	s.write(t)

	require.NoError(t, s.sender.SendDue(t.Context()))
	require.Len(t, s.host.received(), 1)

	require.Empty(t, s.pending(t, s.now.Add(time.Second)), "it waits out its backoff")
	require.Len(t, s.pending(t, s.now.Add(time.Minute)), 1, "then it is due again")
}

func TestSenderDropsAnUpdateTheAuthorityRejects(t *testing.T) {
	s := newSetup(t, http.StatusForbidden, true)
	s.write(t)

	require.NoError(t, s.sender.SendDue(t.Context()))

	require.Len(t, s.host.received(), 1)
	require.Empty(t, s.pending(t, s.now.Add(time.Hour)), "a rejection is final")
}

func TestSenderRetriesWhenTheSpaceDoesNotExistYet(t *testing.T) {
	// An inbox is created when its member first signs in, which can be after
	// a group has written an invite into it.
	s := newSetup(t, http.StatusBadRequest, true)
	s.host.body = `{"error":"SpaceNotFound","message":"Space not found"}`
	s.write(t)

	require.NoError(t, s.sender.SendDue(t.Context()))
	require.Len(t, s.host.received(), 1)

	require.Len(t, s.pending(t, s.now.Add(time.Minute)), 1, "it is tried again")
}

func TestSenderDropsAnUpdateItCannotSign(t *testing.T) {
	s := newSetup(t, http.StatusOK, false)
	s.write(t)

	require.NoError(t, s.sender.SendDue(t.Context()))

	require.Empty(t, s.host.received(), "no key for the repo, so nothing is sent")
	require.Empty(t, s.pending(t, s.now.Add(time.Hour)))
}

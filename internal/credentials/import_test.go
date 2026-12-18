package credentials_test

import (
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

func TestStoreImportConnection(t *testing.T) {
	s, _, _ := newStore(t)
	conn, err := s.ImportConnection(
		t.Context(),
		formInput(),
		credentials.Credential{Data: []byte("imported")},
	)
	require.NoError(t, err)
	require.True(t, conn.HasCredential)
	require.Equal(t, credentials.StatusActive, conn.Status)

	_, src, err := s.LoadSource(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "imported", string(src.Credential.Data))

	evs, err := s.ListEvents(t.Context(), orgA, conn.ID, 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, "connect", evs[0].Action)
	require.Equal(t, "import", evs[0].Detail)
}

func TestStoreImportConnectionRejectsReconnect(t *testing.T) {
	s, _, _ := newStore(t)
	existing, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.NoError(t, err)

	in := formInput()
	in.Reconnect = existing.ID
	_, err = s.ImportConnection(t.Context(), in, credentials.Credential{Data: []byte("x")})
	require.Error(t, err)

	conns, err := s.ListConnections(t.Context(), orgA, member)
	require.NoError(t, err)
	require.Len(t, conns, 1)
	_, src, err := s.LoadSource(t.Context(), orgA, existing.ID)
	require.NoError(t, err)
	require.Equal(t, "t", string(src.Credential.Data))
}

func TestStoreCompleteConnectionByStateUsesFlowActor(t *testing.T) {
	s, _, _ := newStore(t)
	state := startAndState(t, s, formInput())
	conn, err := s.CompleteConnectionByState(t.Context(), state, url.Values{"code": {"abc"}})
	require.NoError(t, err)
	require.Equal(t, member, conn.Member)

	evs, err := s.ListEvents(t.Context(), orgA, conn.ID, 10, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, member, evs[0].Actor)

	_, err = s.CompleteConnectionByState(t.Context(), state, url.Values{"code": {"abc"}})
	require.ErrorIs(t, err, credentials.ErrFlowNotFound)
}

func TestStoreCompleteConnectionByStateRejectsOrgFlow(t *testing.T) {
	s, _, _ := newStore(t)
	in := formInput()
	in.Member = ""
	state := startAndState(t, s, in)
	_, err := s.CompleteConnectionByState(t.Context(), state, url.Values{"code": {"abc"}})
	require.ErrorIs(t, err, credentials.ErrDenied)

	conns, err := s.ListConnections(t.Context(), orgA, "")
	require.NoError(t, err)
	require.Empty(t, conns)
}

func TestStoreListClientConnections(t *testing.T) {
	s, _, _ := newStore(t)
	x, err := s.PutClient(t.Context(), orgA,
		credentials.NewClient{App: "fake", Name: "x", ClientID: "x"})
	require.NoError(t, err)
	y, err := s.PutClient(t.Context(), orgA,
		credentials.NewClient{App: "fake", Name: "y", ClientID: "y"})
	require.NoError(t, err)

	add := func(m, name string, client credentials.ClientID) {
		in := formInput()
		in.Member = syntax.DID("did:plc:" + m)
		if m == "" {
			in.Member = ""
		}
		in.Name = name
		in.Client = client
		_, err := s.ImportConnection(t.Context(), in, credentials.Credential{Data: []byte("t")})
		require.NoError(t, err)
	}
	add("b", "conn", x.ID)
	add("a", "conn", x.ID)
	add("a", "other", y.ID)
	add("", "org", x.ID)

	got, err := s.ListClientConnections(t.Context(), orgA, x.ID)
	require.NoError(t, err)
	require.Len(t, got, 3)
	require.Equal(t, "org", got[0].Name)
	require.Equal(t, "did:plc:a", string(got[1].Member))
	require.Equal(t, "did:plc:b", string(got[2].Member))

	got, err = s.ListClientConnections(t.Context(), orgB, x.ID)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestStoreImportConnectionIgnoresCallerAccount(t *testing.T) {
	s, _, _ := newStore(t)
	in := formInput()
	in.Params = credentials.Params{credentials.AccountParam: "forged"}
	conn, err := s.ImportConnection(t.Context(), in, credentials.Credential{Data: []byte("t")})
	require.NoError(t, err)
	require.Empty(t, conn.Account)
	require.NotContains(t, conn.Params, credentials.AccountParam)
}

package credentials_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
)

const member = syntax.DID("did:plc:member")

func formInput() credentials.ConnectInput {
	return credentials.ConnectInput{
		Org: orgA, Member: member, Provider: "fake", Name: "mine",
		Actor: member,
	}
}

func TestConnectWithFormStoresEncrypted(t *testing.T) {
	s, db, _ := newStore(t)
	conn, err := s.ConnectWithForm(
		t.Context(),
		formInput(),
		map[string]string{"token": "sekret-token"},
	)
	require.NoError(t, err)
	require.Equal(t, credentials.StatusActive, conn.Status)
	require.True(t, conn.HasCredential)

	var enc string
	require.NoError(t, db.Raw(
		"SELECT credential_enc FROM credential_connections WHERE id = ?", conn.ID,
	).Scan(&enc).Error)
	require.NotEmpty(t, enc)
	require.NotContains(t, enc, "sekret-token")

	_, src, err := s.LoadSource(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "sekret-token", string(src.Credential.Data))
}

type noForm struct{ credentials.Provider }

func TestConnectWithFormUnsupported(t *testing.T) {
	fake := credtest.NewFake("fake", "api.example.com")
	reg, err := credentials.NewRegistry(noForm{fake})
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	_, err = s.ConnectWithForm(t.Context(), formInput(), nil)
	require.ErrorIs(t, err, credentials.ErrNotSupported)
	_, err = s.StartConnection(t.Context(), formInput(), "https://pear/cb")
	require.ErrorIs(t, err, credentials.ErrNotSupported)
}

func startAndState(t *testing.T, s *credentials.Store, in credentials.ConnectInput) string {
	t.Helper()
	authURL, err := s.StartConnection(t.Context(), in, "https://pear/cb")
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "api.example.com", u.Host)
	state := u.Query().Get("state")
	require.NotEmpty(t, state)
	return state
}

func TestRedirectFlowRoundTrip(t *testing.T) {
	s, _, _ := newStore(t)
	state := startAndState(t, s, formInput())
	conn, err := s.CompleteConnection(t.Context(), state, url.Values{"code": {"abc"}})
	require.NoError(t, err)
	require.Equal(t, credentials.StatusActive, conn.Status)
	require.Equal(t, orgA, conn.Org)
	_, src, err := s.LoadSource(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "abc", string(src.Credential.Data))
}

func TestStateConsumedOnce(t *testing.T) {
	s, _, _ := newStore(t)
	state := startAndState(t, s, formInput())
	_, err := s.CompleteConnection(t.Context(), state, url.Values{"code": {"abc"}})
	require.NoError(t, err)
	_, err = s.CompleteConnection(t.Context(), state, url.Values{"code": {"abc"}})
	require.ErrorIs(t, err, credentials.ErrFlowNotFound)
	_, err = s.CompleteConnection(t.Context(), "unknown", url.Values{})
	require.ErrorIs(t, err, credentials.ErrFlowNotFound)
}

func TestStateExpires(t *testing.T) {
	now := time.Now()
	s, _, _ := newStore(t, credentials.WithClock(func() time.Time { return now }))
	state := startAndState(t, s, formInput())
	now = now.Add(11 * time.Minute)
	_, err := s.CompleteConnection(t.Context(), state, url.Values{"code": {"abc"}})
	require.ErrorIs(t, err, credentials.ErrFlowNotFound)
}

func gatewayGrant(t *testing.T, db *gorm.DB, id credentials.ConnectionID) []string {
	t.Helper()
	var consumers []string
	require.NoError(t, db.Raw(
		"SELECT consumer FROM credential_grants WHERE connection_id = ?", id,
	).Scan(&consumers).Error)
	return consumers
}

func TestMemberConnectionGrantedToGateway(t *testing.T) {
	s, db, _ := newStore(t)
	conn, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Equal(t, []string{"pear:mcp-gateway"}, gatewayGrant(t, db, conn.ID))
	var actions string
	require.NoError(t, db.Raw(
		"SELECT actions FROM credential_grants WHERE connection_id = ?", conn.ID,
	).Scan(&actions).Error)
	require.JSONEq(t, `["proxy"]`, actions)

	// An org connection is not auto-granted.
	in := formInput()
	in.Member = ""
	in.Name = "org-wide"
	oc, err := s.ConnectWithForm(t.Context(), in, map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Empty(t, gatewayGrant(t, db, oc.ID))
}

func TestNameTaken(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	_, err = s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.ErrorIs(t, err, credentials.ErrNameTaken)
}

func TestReconnectKeepsGrants(t *testing.T) {
	s, db, _ := newStore(t)
	conn, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "old"})
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"UPDATE credential_connections SET status = ?, refresh_failures = 3, last_refresh_error = 'x' WHERE id = ?",
		string(credentials.StatusNeedsReauth),
		conn.ID,
	).Error)

	in := formInput()
	in.Reconnect = conn.ID
	in.Name = "ignored"
	got, err := s.ConnectWithForm(t.Context(), in, map[string]string{"token": "new"})
	require.NoError(t, err)
	require.Equal(t, conn.ID, got.ID)
	require.Equal(t, "mine", got.Name)
	require.Equal(t, credentials.StatusActive, got.Status)
	require.Empty(t, got.LastRefreshError)

	var failures int
	require.NoError(t, db.Raw(
		"SELECT refresh_failures FROM credential_connections WHERE id = ?", conn.ID,
	).Scan(&failures).Error)
	require.Zero(t, failures)
	require.Equal(t, []string{"pear:mcp-gateway"}, gatewayGrant(t, db, conn.ID))
	_, src, err := s.LoadSource(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "new", string(src.Credential.Data))

	// Another org cannot reconnect it.
	in.Org = orgB
	_, err = s.ConnectWithForm(t.Context(), in, map[string]string{"token": "x"})
	require.ErrorIs(t, err, credentials.ErrNotFound)
}

type paramHosts struct{ *credtest.FakeProvider }

func (paramHosts) Hosts(
	params credentials.Params,
	_ credentials.Params,
) ([]credentials.HostRule, error) {
	return []credentials.HostRule{credentials.HostRule(params["host"])}, nil
}

func TestReconnectHostChanged(t *testing.T) {
	reg, err := credentials.NewRegistry(paramHosts{credtest.NewFake("fake", "")})
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	in := formInput()
	in.Params = credentials.Params{"host": "api.example.com"}
	conn, err := s.ConnectWithForm(t.Context(), in, map[string]string{"token": "old"})
	require.NoError(t, err)

	in.Reconnect = conn.ID
	in.Params = credentials.Params{"host": "evil.example.com"}
	_, err = s.ConnectWithForm(t.Context(), in, map[string]string{"token": "new"})
	require.ErrorIs(t, err, credentials.ErrHostChanged)
	_, src, err := s.LoadSource(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "old", string(src.Credential.Data))

	in.Params = credentials.Params{"host": "api.example.com"}
	_, err = s.ConnectWithForm(t.Context(), in, map[string]string{"token": "new"})
	require.NoError(t, err)
}

type hooked struct{ *credtest.FakeProvider }

func (hooked) AfterConnect(
	_ context.Context,
	_ *http.Client,
	params credentials.Params,
) (credentials.Params, error) {
	out := credentials.Params{"after": "yes"}
	for k, v := range params {
		out[k] = v
	}
	return out, nil
}

func TestAfterConnectParamsSaved(t *testing.T) {
	reg, err := credentials.NewRegistry(hooked{credtest.NewFake("fake", "api.example.com")})
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	in := formInput()
	in.Params = credentials.Params{"k": "v"}
	conn, err := s.ConnectWithForm(t.Context(), in, map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Equal(t, credentials.Params{"after": "yes", "k": "v"}, conn.Params)
	got, err := s.GetConnection(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, conn.Params, got.Params)
}

type noHosts struct{ *credtest.FakeProvider }

func (noHosts) Hosts(credentials.Params, credentials.Params) ([]credentials.HostRule, error) {
	return nil, nil
}

func TestConnectRequiresHosts(t *testing.T) {
	reg, err := credentials.NewRegistry(noHosts{credtest.NewFake("fake", "api.example.com")})
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	_, err = s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.Error(t, err)
	list, err := s.ListConnections(t.Context(), orgA, member)
	require.NoError(t, err)
	require.Empty(t, list)
}

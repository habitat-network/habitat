package credentials_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
)

const member = syntax.DID("did:plc:member")

func formInput() credentials.ConnectInput {
	return credentials.ConnectInput{
		Org: orgA, Member: member, Provider: "fake.example", Name: "mine",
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

func TestConnectWithFormUnsupported(t *testing.T) {
	redirectOnly := credtest.NewFake("fake.example", "api.example.com").Provider()
	redirectOnly.Form = nil
	reg, err := credentials.NewRegistry(redirectOnly)
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	_, err = s.ConnectWithForm(t.Context(), formInput(), nil)
	require.ErrorIs(t, err, credentials.ErrNotSupported)

	formOnly := credtest.NewFake("fake.example", "api.example.com").Provider()
	formOnly.Redirect = nil
	reg, err = credentials.NewRegistry(formOnly)
	require.NoError(t, err)
	s = newStoreWithRegistry(t, reg)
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
	conn, err := s.CompleteConnection(t.Context(), member, state, url.Values{"code": {"abc"}})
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
	_, err := s.CompleteConnection(t.Context(), member, state, url.Values{"code": {"abc"}})
	require.NoError(t, err)
	_, err = s.CompleteConnection(t.Context(), member, state, url.Values{"code": {"abc"}})
	require.ErrorIs(t, err, credentials.ErrFlowNotFound)
	_, err = s.CompleteConnection(t.Context(), member, "unknown", url.Values{})
	require.ErrorIs(t, err, credentials.ErrFlowNotFound)
}

func TestStateExpires(t *testing.T) {
	now := time.Now()
	s, _, _ := newStore(t, credentials.WithClock(func() time.Time { return now }))
	state := startAndState(t, s, formInput())
	now = now.Add(11 * time.Minute)
	_, err := s.CompleteConnection(t.Context(), member, state, url.Values{"code": {"abc"}})
	require.ErrorIs(t, err, credentials.ErrFlowNotFound)
}

func TestNameTaken(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	_, err = s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.ErrorIs(t, err, credentials.ErrNameTaken)
}

func TestReconnectReplacesCredential(t *testing.T) {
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
	_, src, err := s.LoadSource(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "new", string(src.Credential.Data))

	// Another org cannot reconnect it.
	in.Org = orgB
	_, err = s.ConnectWithForm(t.Context(), in, map[string]string{"token": "x"})
	require.ErrorIs(t, err, credentials.ErrNotFound)
}

func TestReconnectHostChanged(t *testing.T) {
	p := credtest.NewFake("fake.example", "").Provider()
	p.Hosts = func(params credentials.Params) ([]credentials.HostRule, error) {
		return []credentials.HostRule{credentials.HostRule(params["host"])}, nil
	}
	reg, err := credentials.NewRegistry(p)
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

// hooked is a ConnectHook that adds a param.
type hooked struct{}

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
	p := credtest.NewFake("fake.example", "api.example.com").Provider()
	p.AfterConnect = hooked{}
	reg, err := credentials.NewRegistry(p)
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

func TestConnectRequiresHosts(t *testing.T) {
	p := credtest.NewFake("fake.example", "api.example.com").Provider()
	p.Hosts = func(credentials.Params) ([]credentials.HostRule, error) { return nil, nil }
	reg, err := credentials.NewRegistry(p)
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	_, err = s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.Error(t, err)
	list, err := s.ListConnections(t.Context(), orgA, member)
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestCompleteConnectionRefusesOtherCaller(t *testing.T) {
	s, _, _ := newStore(t)
	state := startAndState(t, s, formInput())
	_, err := s.CompleteConnection(t.Context(), alice, state, url.Values{"code": {"abc"}})
	require.ErrorIs(t, err, credentials.ErrDenied)
	require.ErrorIs(t, err, credentials.ErrFlowCaller)
	list, err := s.ListConnections(t.Context(), orgA, member)
	require.NoError(t, err)
	require.Empty(t, list)
	ev := lastEvent(t, s, orgA)
	require.Equal(t, "connect", ev.Action)
	require.Equal(t, "denied", ev.Outcome)
	require.Equal(t, alice, ev.Actor)

	// The flow is spent: its actor cannot complete it after the refusal.
	_, err = s.CompleteConnection(t.Context(), member, state, url.Values{"code": {"abc"}})
	require.ErrorIs(t, err, credentials.ErrFlowNotFound)

	in := formInput()
	in.Actor = ""
	_, err = s.StartConnection(t.Context(), in, "https://pear/cb")
	require.Error(t, err)
}

// nilParams completes a redirect flow returning no params, as the OAuth2
// helper does.
type nilParams struct{ *credtest.FakeProvider }

func (p nilParams) Complete(
	ctx context.Context,
	in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	c, _, err := p.FakeProvider.Complete(ctx, in)
	return c, nil, err
}

func TestRedirectFlowKeepsParams(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	p := fake.Provider()
	p.Redirect = nilParams{fake}
	reg, err := credentials.NewRegistry(p)
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	in := formInput()
	in.Params = credentials.Params{"workspace": "w1"}
	state := startAndState(t, s, in)
	conn, err := s.CompleteConnection(t.Context(), member, state, url.Values{"code": {"abc"}})
	require.NoError(t, err)
	require.Equal(t, credentials.Params{"workspace": "w1"}, conn.Params)
}

func TestReconnectSignsInAtTheConnectionsOwnHost(t *testing.T) {
	fake := credtest.NewFake("fake.example", "api.example.com")
	var began credentials.Params
	fake.BeginFunc = func(in credentials.BeginInput) { began = in.Params }
	p := fake.Provider()
	p.CheckLoginHost = func(string) error { return nil }
	reg, err := credentials.NewRegistry(p)
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg)
	connect := func(in credentials.ConnectInput) credentials.Connection {
		t.Helper()
		state := startAndState(t, s, in)
		conn, err := s.CompleteConnection(t.Context(), member, state, url.Values{"code": {"abc"}})
		require.NoError(t, err)
		return conn
	}
	in := formInput()
	in.Params = credentials.Params{credentials.LoginHostParam: "sandbox.example.com"}
	conn := connect(in)

	again := formInput()
	again.Reconnect = conn.ID
	for range 2 { // The host is kept for the next reconnect too.
		got := connect(again)
		require.Equal(t, "sandbox.example.com", began[credentials.LoginHostParam])
		require.Equal(t, "sandbox.example.com", got.Params[credentials.LoginHostParam])
	}

	// Another member's connection tells nobody its host.
	began = nil
	other := again
	other.Member, other.Actor = "did:plc:other", "did:plc:other"
	_, err = s.StartConnection(t.Context(), other, "https://pear/cb")
	require.ErrorIs(t, err, credentials.ErrNotFound)
	require.Nil(t, began)

	// A host the input names is the one used.
	again.Params = credentials.Params{credentials.LoginHostParam: "acme.example.com"}
	got := connect(again)
	require.Equal(t, "acme.example.com", began[credentials.LoginHostParam])
	require.Equal(t, "acme.example.com", got.Params[credentials.LoginHostParam])
}

// lookup is a provider whose AfterConnect calls the source with the client
// it is given, as a Slack provider looks up its workspace.
type lookup struct {
	*credtest.FakeProvider
	url, otherURL string
	otherErr      error
}

func (p *lookup) AfterConnect(
	ctx context.Context,
	client *http.Client,
	params credentials.Params,
) (credentials.Params, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, p.otherURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
	} else {
		p.otherErr = err
	}
	return credentials.Params{"workspace": resp.Header.Get("X-Workspace")}, nil
}

// failingTransport fails every request, standing for the client the hook
// must not be given.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("wrong client")
}

func TestAfterConnectClientAppliesCredential(t *testing.T) {
	var auth atomic.Value
	ts, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))
		w.Header().Set("X-Workspace", "T123")
	})
	port := ts.URL[strings.LastIndex(ts.URL, ":"):]
	p := &lookup{
		FakeProvider: credtest.NewFake("fake.example", "127.0.0.1"),
		url:          ts.URL + "/auth.test",
		otherURL:     "https://localhost" + port + "/",
	}
	prov := p.Provider()
	prov.AfterConnect = p
	reg, err := credentials.NewRegistry(prov)
	require.NoError(t, err)
	wrong := &http.Client{Transport: failingTransport{}}

	// A member connection connects with the private client.
	s := newStoreWithRegistry(t, reg, credentials.WithHTTPClients(wrong, ts.Client()))
	conn, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t-1"})
	require.NoError(t, err)
	require.Equal(t, "Bearer t-1", auth.Load())
	require.Equal(t, credentials.Params{"workspace": "T123"}, conn.Params)
	require.ErrorIs(t, p.otherErr, credentials.ErrHostNotAllowed)

	// An org connection with the public one.
	s = newStoreWithRegistry(t, reg, credentials.WithHTTPClients(ts.Client(), wrong))
	in := formInput()
	in.Member = ""
	_, err = s.ConnectWithForm(t.Context(), in, map[string]string{"token": "t-2"})
	require.NoError(t, err)
	require.Equal(t, "Bearer t-2", auth.Load())
}

// reports is a ConnectHook that returns fixed params, as a provider that
// looks up the vendor account does.
type reports struct{ params credentials.Params }

func (r *reports) AfterConnect(
	context.Context,
	*http.Client,
	credentials.Params,
) (credentials.Params, error) {
	return mergeTestParams(r.params), nil
}

func mergeTestParams(p credentials.Params) credentials.Params {
	out := credentials.Params{}
	for k, v := range p {
		out[k] = v
	}
	return out
}

func storeReporting(t *testing.T, h *reports) *credentials.Store {
	t.Helper()
	p := credtest.NewFake("fake.example", "api.example.com").Provider()
	p.AfterConnect = h
	reg, err := credentials.NewRegistry(p)
	require.NoError(t, err)
	return newStoreWithRegistry(t, reg)
}

func TestConnectStoresAccount(t *testing.T) {
	s := storeReporting(t, &reports{credentials.Params{
		credentials.AccountParam: "acme", "team": "T1",
	}})
	conn, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Equal(t, "acme", conn.Account)
	require.Equal(t, credentials.Params{"team": "T1"}, conn.Params)

	got, err := s.GetConnection(t.Context(), orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "acme", got.Account)
	require.Equal(t, credentials.Params{"team": "T1"}, got.Params)
	list, err := s.ListConnections(t.Context(), orgA, member)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "acme", list[0].Account)
}

func TestConnectWithoutAccount(t *testing.T) {
	s, _, _ := newStore(t)
	conn, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Empty(t, conn.Account)
	require.NotContains(t, conn.Params, credentials.AccountParam)
}

func TestReconnectReplacesAccount(t *testing.T) {
	h := &reports{credentials.Params{credentials.AccountParam: "acme"}}
	s := storeReporting(t, h)
	conn, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Equal(t, "acme", conn.Account)

	h.params = credentials.Params{credentials.AccountParam: "globex"}
	in := formInput()
	in.Reconnect = conn.ID
	got, err := s.ConnectWithForm(t.Context(), in, map[string]string{"token": "t2"})
	require.NoError(t, err)
	require.Equal(t, "globex", got.Account)
	require.Empty(t, got.Params)
}

func TestConnectIgnoresCallerAccount(t *testing.T) {
	s, _, _ := newStore(t)
	in := formInput()
	in.Params = credentials.Params{credentials.AccountParam: "forged"}
	conn, err := s.ConnectWithForm(t.Context(), in, map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Empty(t, conn.Account)
	require.NotContains(t, conn.Params, credentials.AccountParam)
}

func TestConnectWithFormMemberUsesNoClientBesideRedirect(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.PutClient(t.Context(), orgA, orgClient("org"))
	require.NoError(t, err)
	conn, err := s.ConnectWithForm(t.Context(), formInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	require.Empty(t, conn.Client)
	org, err := s.ConnectWithForm(t.Context(), orgFormInput(), map[string]string{"token": "t"})
	require.NoError(t, err)
	require.NotEmpty(t, org.Client)
}

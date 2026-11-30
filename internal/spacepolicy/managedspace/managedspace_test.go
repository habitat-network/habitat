package managedspace_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	authority = syntax.DID("did:plc:owner")
	app       = syntax.DID("did:web:app.test")
	subscribe = syntax.DID("did:plc:subscriber")
	stranger  = syntax.DID("did:plc:stranger")
)

var space = habitat_syntax.ConstructSpaceURI(authority, "com.example.news", "self")

type call struct {
	repo   syntax.DID
	client *spacepolicy.ClientID
}

// fakeChecker answers from a table and records its calls.
type fakeChecker struct {
	access map[syntax.DID]managedspace.Access
	err    error
	calls  []call
}

func (f *fakeChecker) CheckAccess(
	_ context.Context,
	_ string,
	_ habitat_syntax.SpaceURI,
	repo syntax.DID,
	client *spacepolicy.ClientID,
) (managedspace.Access, error) {
	f.calls = append(f.calls, call{repo, client})
	return f.access[repo], f.err
}

func parse(t *testing.T, checker managedspace.Checker, raw string) spacepolicy.Config {
	t.Helper()
	cfg, err := managedspace.New(checker, nil).Parse(json.RawMessage(raw))
	require.NoError(t, err)
	return cfg
}

const policyJSON = `{"$type":"com.atproto.managedspace.policy","managingApp":"did:web:app.test#news"}`

func TestParseRequiresManagingApp(t *testing.T) {
	cfg := parse(t, &fakeChecker{}, policyJSON)
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.JSONEq(t, policyJSON, string(raw))

	_, err = managedspace.New(&fakeChecker{}, nil).Parse(
		json.RawMessage(`{"$type":"com.atproto.managedspace.policy"}`))
	require.ErrorIs(t, err, spacepolicy.ErrInvalidPolicy)
}

func TestCheckFollowsTheManagingApp(t *testing.T) {
	// A paid newsletter: subscribers read, only the authority writes.
	checker := &fakeChecker{access: map[syntax.DID]managedspace.Access{
		subscribe: {Read: true},
	}}
	cfg := parse(t, checker, policyJSON)
	client := spacepolicy.ClientID("https://reader.example")

	decide := func(did syntax.DID, action spacepolicy.Action, client *spacepolicy.ClientID) spacepolicy.Decision {
		d, err := cfg.Check(t.Context(), spacepolicy.Request{
			Space: space, Actor: spacepolicy.UserActor{DID: did}, Action: action, Client: client,
		})
		require.NoError(t, err)
		return d
	}
	require.True(t, decide(subscribe, spacepolicy.ActionRead, &client).Allowed)
	require.False(t, decide(subscribe, spacepolicy.ActionWrite, nil).Allowed)
	require.False(t, decide(stranger, spacepolicy.ActionRead, nil).Allowed)
	require.False(t, decide(subscribe, spacepolicy.ActionManage, nil).Allowed)

	// Reads pass the attested client; writes never do.
	require.Equal(t, []call{
		{subscribe, &client}, {subscribe, nil}, {stranger, nil},
	}, checker.calls)
	require.False(t, decide(subscribe, spacepolicy.ActionWrite, &client).Allowed)
	require.Nil(t, checker.calls[len(checker.calls)-1].client)
}

func TestCheckDeniesAnonymousWithoutAsking(t *testing.T) {
	checker := &fakeChecker{}
	d, err := parse(t, checker, policyJSON).Check(t.Context(), spacepolicy.Request{
		Space: space, Actor: spacepolicy.AnonymousActor{}, Action: spacepolicy.ActionRead,
	})
	require.NoError(t, err)
	require.False(t, d.Allowed)
	require.Empty(t, checker.calls)
}

func TestCheckFailsClosedWhenTheAppFails(t *testing.T) {
	checker := &fakeChecker{err: errors.New("down")}
	d, err := parse(t, checker, policyJSON).Check(t.Context(), spacepolicy.Request{
		Space: space, Actor: spacepolicy.UserActor{DID: subscribe}, Action: spacepolicy.ActionRead,
	})
	require.Error(t, err)
	require.False(t, d.Allowed)
}

type fakeKeys struct{ key atcrypto.PrivateKey }

func (f fakeKeys) PrivateKeyForDID(context.Context, syntax.DID) (atcrypto.PrivateKey, error) {
	if f.key == nil {
		return nil, identity.ErrDIDNotFound
	}
	return f.key, nil
}

func TestClientCallsCheckAccessWithServiceAuth(t *testing.T) {
	var gotAuth, gotQuery, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotQuery, gotPath = r.Header.Get("Authorization"), r.URL.RawQuery, r.URL.Path
		_, _ = w.Write([]byte(`{"read":true,"write":false}`))
	}))
	defer srv.Close()

	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: app,
		Services: map[string]identity.ServiceEndpoint{
			"news": {Type: "NewsService", URL: srv.URL},
		},
	})
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	c := managedspace.NewClient(dir, fakeKeys{key}, srv.Client())

	client := spacepolicy.ClientID("https://reader.example")
	access, err := c.CheckAccess(t.Context(), "did:web:app.test#news", space, subscribe, &client)
	require.NoError(t, err)
	require.Equal(t, managedspace.Access{Read: true}, access)
	require.Equal(t, "/xrpc/com.atproto.managedspace.checkAccess", gotPath)
	require.Contains(t, gotQuery, "clientId=https%3A%2F%2Freader.example")
	require.Contains(t, gotQuery, "repo=did%3Aplc%3Asubscriber")
	require.Contains(t, gotAuth, "Bearer ")

	// A write check passes no clientId.
	_, err = c.CheckAccess(t.Context(), "did:web:app.test#news", space, subscribe, nil)
	require.NoError(t, err)
	require.NotContains(t, gotQuery, "clientId")
}

func TestClientFailsClosed(t *testing.T) {
	status := http.StatusOK
	body := `{"read":true,"write":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:      app,
		Services: map[string]identity.ServiceEndpoint{"news": {URL: srv.URL}},
	})
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)

	check := func(keys fakeKeys, managingApp string) error {
		_, err := managedspace.NewClient(dir, keys, srv.Client()).
			CheckAccess(t.Context(), managingApp, space, subscribe, nil)
		return err
	}
	require.NoError(t, check(fakeKeys{key}, "did:web:app.test#news"))
	require.Error(t, check(fakeKeys{}, "did:web:app.test#news"), "authority not hosted here")
	require.Error(t, check(fakeKeys{key}, "did:web:app.test"), "no service id")
	require.Error(t, check(fakeKeys{key}, "did:web:app.test#other"), "unknown service")
	require.Error(t, check(fakeKeys{key}, "did:web:gone.test#news"), "unresolvable app")

	status = http.StatusInternalServerError
	require.Error(t, check(fakeKeys{key}, "did:web:app.test#news"))
	status, body = http.StatusOK, `not json`
	require.Error(t, check(fakeKeys{key}, "did:web:app.test#news"))
}

func TestReadersCannotBeListed(t *testing.T) {
	cfg := parse(t, &fakeChecker{}, policyJSON)
	got, err := cfg.Readers(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, spacepolicy.Audience{}, got)
}

package authorize

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/connections"
	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/signin"
)

// pearSetup is what a test chooses about the pear it runs. Every field but
// logins has a default, given beside it.
type pearSetup struct {
	logins    *login.Router      // required
	directory identity.Directory // one that resolves everyone to testPerson
	db        *gorm.DB           // a new one
	kv        keyval.Store       // a new one
	groups    testGroups         // fakeGroups{}
	creator   GroupCreator       // nil: no prompt=create
	// credentials and providers are nil by default, for no credentials.
	credentials connections.Store
	providers   connections.Providers
	meter       metric.Meter      // one that records nothing
	outbound    http.RoundTripper // for clients' documents: one that reaches any address
}

// testGroups is the part of an atgrp.Store that authorize and connections use.
type testGroups interface {
	Groups
	connections.Roles
}

// testPear is the OAuth part of pear, for tests to serve.
type testPear struct {
	*oauthserver.OAuthServer
	issuer    string
	signin    *signin.Service
	authorize *Service
	// now is the clock sign-ins are recorded and expire by. A test may move it.
	now func() time.Time
}

// newPear puts the packages together as services.New does.
func newPear(t *testing.T, s pearSetup) *testPear {
	t.Helper()
	if s.directory == nil {
		s.directory = pdsoauth.NewDummyDirectory("http://pds.url")
	}
	if s.db == nil {
		s.db = dbtestutil.NewDB(t, oauthserver.Models())
	}
	if s.kv == nil {
		s.kv = keyval_testutil.New(t)
	}
	if s.groups == nil {
		s.groups = fakeGroups{}
	}
	if s.meter == nil {
		s.meter = noop.Meter{}
	}
	var opts []oauthserver.Option
	if s.outbound != nil {
		opts = append(opts, oauthserver.WithOutboundClient(&http.Client{Transport: s.outbound}))
	}
	p := &testPear{issuer: mcpTestOrigin, now: time.Now}
	var err error
	p.signin, err = signin.New(
		s.logins, s.directory, nil, s.groups.IsGroup, s.kv, noop.Meter{},
		func() time.Time { return p.now() },
	)
	require.NoError(t, err)
	conns := connections.New(s.credentials, s.providers, s.groups, p.signin, s.kv, p.issuer)
	p.OAuthServer, err = oauthserver.NewOAuthServer(
		encrypt.TestKey, s.directory, s.db, s.kv, noop.Meter{}, p.issuer,
		oauthserver.NewJWTBearerStore(),
		oauthserver.Hooks{
			CheckScopes: conns.CheckRequested,
			CheckHint: func(ctx context.Context, hint string) error {
				_, err := p.signin.Resolve(ctx, hint)
				return err
			},
			CodeExchanged: RecordAppAccess(s.groups),
		},
		opts...,
	)
	require.NoError(t, err)
	p.authorize, err = New(
		p.OAuthServer, p.signin, conns, s.groups, s.creator, s.directory, s.kv, s.meter,
	)
	require.NoError(t, err)
	return p
}

// hookedStore calls its hook ahead of the operations that can race, so that a
// test can make something else happen in between.
type hookedStore struct {
	keyval.Store
	namespace string
	hook      *storeHook
}

// storeHook is what a hookedStore calls, if set. Set it between requests only.
type storeHook struct {
	// store is the one below, which calls nothing.
	store  keyval.Store
	before func(op, namespace string)
	// after is for Delete only.
	after func(namespace string)
}

// newHookedStore returns a store and the hook of it and every store derived
// from it.
func newHookedStore(t *testing.T) (keyval.Store, *storeHook) {
	t.Helper()
	hook := &storeHook{store: keyval_testutil.New(t)}
	return hookedStore{Store: hook.store, hook: hook}, hook
}

// once makes the next op in namespace run do first. What do asks of the store
// runs nothing.
func (h *storeHook) once(op, namespace string, do func()) {
	var ran atomic.Bool
	h.before = func(o, ns string) {
		if o == op && ns == namespace && ran.CompareAndSwap(false, true) {
			do()
		}
	}
}

func (s hookedStore) call(op string) {
	if s.hook.before != nil {
		s.hook.before(op, s.namespace)
	}
}

func (s hookedStore) Namespace(ns string) keyval.Store {
	return hookedStore{Store: s.Store.Namespace(ns), namespace: ns, hook: s.hook}
}

func (s hookedStore) Get(ctx context.Context, key string, dst any) error {
	s.call("Get")
	return s.Store.Get(ctx, key, dst)
}

func (s hookedStore) PutIfAbsent(
	ctx context.Context, key string, value any, ttl time.Duration,
) error {
	s.call("PutIfAbsent")
	return s.Store.PutIfAbsent(ctx, key, value, ttl)
}

func (s hookedStore) PutIfPresent(
	ctx context.Context, key string, value any, ttl time.Duration,
) error {
	s.call("PutIfPresent")
	return s.Store.PutIfPresent(ctx, key, value, ttl)
}

func (s hookedStore) Delete(ctx context.Context, key string) error {
	s.call("Delete")
	err := s.Store.Delete(ctx, key)
	if s.hook.after != nil {
		s.hook.after(s.namespace)
	}
	return err
}

func (s hookedStore) Consume(ctx context.Context, key string, dst any) error {
	s.call("Consume")
	return s.Store.Consume(ctx, key, dst)
}

// raceTimeout is how long a test waits for the other side of a race. It is
// shorter than pear lets a load wait for another.
const raceTimeout = 5 * time.Second

// receive returns what ch gives, failing the test if it doesn't in time.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(raceTimeout):
		t.Error("nothing happened in time")
		var zero T
		return zero
	}
}

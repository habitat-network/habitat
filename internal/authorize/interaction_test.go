package authorize

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/telemetry/testutil"
)

func TestInteractionStore(t *testing.T) {
	setup := func(t *testing.T) (*interactionStore, interaction) {
		t.Helper()
		s := newInteractionStore(keyval_testutil.New(t))
		i := interaction{
			ID: "request", Browser: "browser", Door: oauthserver.ATProto,
			Form:    url.Values{"scope": {"atproto"}},
			Account: testGroup, Actor: didA, SignIn: "attempt",
			Named: named{Display: "alice.example.com", DID: didA, Fixed: true},
		}
		require.NoError(t, s.create(t.Context(), i))
		return s, i
	}

	t.Run("create refuses an ID that exists", func(t *testing.T) {
		s, i := setup(t)
		again := i
		again.Browser = "another"
		require.ErrorIs(t, s.create(t.Context(), again), keyval.ErrAlreadyExists)
		got, ok := s.load(t.Context(), i.ID, i.Browser)
		require.True(t, ok)
		require.Equal(t, i, got)
	})

	t.Run("load refuses another browser", func(t *testing.T) {
		s, i := setup(t)
		got, ok := s.load(t.Context(), i.ID, "another")
		require.False(t, ok)
		require.Empty(t, got)
	})

	t.Run("load refuses an expired one", func(t *testing.T) {
		s, i := setup(t)
		require.NoError(t, s.kv.Put(t.Context(), i.ID, i, -1))
		_, ok := s.load(t.Context(), i.ID, i.Browser)
		require.False(t, ok)
	})

	t.Run("save doesn't bring back a finished one", func(t *testing.T) {
		s, i := setup(t)
		i.Actor = didB
		require.NoError(t, s.save(t.Context(), i))
		require.NoError(t, s.finish(t.Context(), i))

		require.ErrorIs(t, s.save(t.Context(), i), keyval.ErrNotFound)

		_, ok := s.load(t.Context(), i.ID, i.Browser)
		require.False(t, ok)
	})

	t.Run("finish succeeds once", func(t *testing.T) {
		s, i := setup(t)
		require.NoError(t, s.finish(t.Context(), i))
		require.ErrorIs(t, s.finish(t.Context(), i), keyval.ErrNotFound)
	})

	t.Run("finish refuses one that changed since it was loaded", func(t *testing.T) {
		s, i := setup(t)
		changed := i
		changed.Account, changed.Actor, changed.SignIn = didB, "", ""
		require.NoError(t, s.save(t.Context(), changed))
		require.ErrorIs(t, s.finish(t.Context(), i), keyval.ErrNotFound)
	})

	t.Run("the group made for it outlasts the claim", func(t *testing.T) {
		s, i := setup(t)
		_, err := s.group(t.Context(), i.ID)
		require.ErrorIs(t, err, keyval.ErrNotFound)
		made := madeGroup{Group: testGroup, Creator: didA}
		claim, err := s.creations.take(t.Context(), i.ID)
		require.NoError(t, err)
		require.NoError(t, s.saveGroup(t.Context(), i.ID, made))

		claim.release(t.Context())

		got, err := s.group(t.Context(), i.ID)
		require.NoError(t, err)
		require.Equal(t, made, got)
	})

	t.Run("end succeeds once", func(t *testing.T) {
		s, i := setup(t)
		require.NoError(t, s.end(t.Context(), i))
		require.ErrorIs(t, s.end(t.Context(), i), keyval.ErrNotFound)
	})
}

func TestClaims(t *testing.T) {
	kv := keyval_testutil.New(t)
	c := claims{kv: kv, ttl: time.Minute}
	ctx := t.Context()
	require.False(t, c.taken(ctx, "request"))
	first, err := c.take(ctx, "request")
	require.NoError(t, err)
	_, err = c.take(ctx, "request")
	require.ErrorIs(t, err, keyval.ErrAlreadyExists)
	require.True(t, c.taken(ctx, "request"))

	first.release(ctx)
	require.False(t, c.taken(ctx, "request"))

	second, err := c.take(ctx, "request")
	require.NoError(t, err)
	first.release(ctx)
	require.True(t, c.taken(ctx, "request"), "the second one's")
	second.release(ctx)
	require.False(t, c.taken(ctx, "request"))

	unread := claims{kv: brokenStore{kv}, ttl: time.Minute}
	require.True(t, unread.taken(ctx, "request"), "it may be")

	abandoned := claims{kv: kv, ttl: -1}
	_, err = abandoned.take(ctx, "another")
	require.NoError(t, err)
	_, err = c.take(ctx, "another")
	require.NoError(t, err, "the first one ran out")
}

// The work a claim is for ends before the claim does, however long the store
// took to write it.
func TestClaimLimitCountsFromBeforeItIsTaken(t *testing.T) {
	kv, hook := newHookedStore(t)
	var writing time.Time
	hook.before = func(string, string) {
		time.Sleep(50 * time.Millisecond)
		writing = time.Now()
	}
	const ttl = 100 * time.Millisecond

	c, err := claims{kv: kv, ttl: ttl}.take(t.Context(), "request")

	require.NoError(t, err)
	ctx, cancel := c.limit(t.Context())
	defer cancel()
	deadline, ok := ctx.Deadline()
	require.True(t, ok)
	require.Less(t, deadline.Sub(writing), ttl*4/5-40*time.Millisecond)
}

// A sign-in only ever counts for whoever it was started for.
func TestChangingWhoSignsInForgetsTheSignIn(t *testing.T) {
	forGroup := interaction{Account: testGroup, Actor: didA, SignIn: "alice's"}
	for name, tt := range map[string]struct {
		change func(i *interaction)
		want   interaction
	}{
		"another account": {
			func(i *interaction) { i.setAccount(didB) }, interaction{Account: didB},
		},
		"the same group, whose member is asked for again": {
			func(i *interaction) { i.setAccount(testGroup) }, interaction{Account: testGroup},
		},
		"another member": {
			func(i *interaction) { i.setActor(didB) },
			interaction{Account: testGroup, Actor: didB},
		},
		"the same member": {func(i *interaction) { i.setActor(didA) }, forGroup},
	} {
		t.Run(name, func(t *testing.T) {
			i := forGroup
			tt.change(&i)
			require.Equal(t, tt.want, i)
		})
	}

	alice := interaction{Account: didA, SignIn: "alice's"}
	again := alice
	again.setAccount(didA)
	require.Equal(t, alice, again)
}

// brokenStore is a store whose reads fail.
type brokenStore struct {
	keyval.Store
}

func (s brokenStore) Namespace(ns string) keyval.Store {
	return brokenStore{s.Store.Namespace(ns)}
}

func (brokenStore) Get(context.Context, string, any) error { return errors.New("store is down") }

// Only a store failure is logged: a request that expired is nothing pear did.
func TestInteractionReadFailureIsLogged(t *testing.T) {
	logs := testutil.CaptureLogs(t)
	kv := keyval_testutil.New(t)

	_, ok := newInteractionStore(kv).load(t.Context(), "request", "browser")
	require.False(t, ok)
	require.Empty(t, logs.String())

	_, ok = newInteractionStore(brokenStore{kv}).load(t.Context(), "request", "browser")
	require.False(t, ok)
	require.Contains(t, logs.String(), "store is down")
}

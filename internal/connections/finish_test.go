package connections

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/keyval"
)

// finished connects slack from a link with a return_to in b, up to the finish
// step, and returns its URL.
func (f *pageFixture) finished(t *testing.T, b *testBrowser) *url.URL {
	t.Helper()
	f.startRedirect(t, b, f.slackReturning())
	finish, err := url.Parse(fromVendor(t, b, vendorCallback))
	require.NoError(t, err)
	require.Len(t, f.store.State.Completes, 1)
	return finish
}

// with is u with one query parameter changed.
func with(u *url.URL, key, value string) string {
	q := u.Query()
	q.Set(key, value)
	return u.Path + "?" + q.Encode()
}

// requireDone requires path to end on pear's own page for a connected account.
func requireDone(b *testBrowser, path string) {
	b.t.Helper()
	inertiaGet(b, path).AssertOK().
		AssertInertia("connections/done").
		AssertProp("message", msgConnected)
}

func TestFinishStep(t *testing.T) {
	t.Run("goes back to the app, also when loaded again", func(t *testing.T) {
		f := newPageFixture(t)
		b := f.signedInAs(t, didA)
		finish := f.finished(t, b).String()
		for range 2 {
			f.requireSentBack(t, b.step(finish), connected())
		}
	})

	t.Run("return_to changed to another site", func(t *testing.T) {
		f := newPageFixture(t)
		b := f.signedInAs(t, didA)
		requireDone(b, with(f.finished(t, b), "return_to", "https://evil.example/oauth-callback"))
	})

	t.Run("client_id changed to an app the org doesn't use", func(t *testing.T) {
		const unused = "https://evil.example/client-metadata.json"
		f := newPageFixture(t)
		b := f.signedInAs(t, didA)
		requireDone(b, with(f.finished(t, b), "client_id", unused))
		require.Zero(t, f.clients.lookups[unused])
	})

	t.Run("in another browser", func(t *testing.T) {
		f := newPageFixture(t)
		finish := f.finished(t, f.signedInAs(t, didA)).String()
		requireError(f.signedInAs(t, didA), finish, http.StatusBadRequest, msgRequestExpired)
	})

	t.Run("unknown state", func(t *testing.T) {
		f := newPageFixture(t)
		b := f.signedInAs(t, didA)
		finish := f.finished(t, b)
		for _, state := range []string{"", "other"} {
			requireError(b, with(finish, "state", state), http.StatusBadRequest, msgRequestExpired)
		}
	})

	t.Run("before the provider sent anyone back", func(t *testing.T) {
		f := newPageFixture(t)
		b := f.signedInAs(t, didA)
		f.startRedirect(t, b, f.slackReturning())
		requireError(b, finishPath+"?state=s1", http.StatusBadRequest, msgRequestExpired)

		// It used nothing up.
		f.requireSentBack(t, b.step(fromVendor(t, b, vendorCallback)), connected())
	})
}

// An app removed from the org while the member was at the provider doesn't get
// them back.
func TestFinishStepAppLostAccess(t *testing.T) {
	f := newPageFixture(t)
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, f.slackReturning())
	f.roles.apps = nil
	f.use()

	requireDone(b, fromVendor(t, b, vendorCallback))
	require.Len(t, f.store.State.Completes, 1)
}

// noOutcomes is a store that can't keep how a connection ended.
type noOutcomes struct{ keyval.Store }

func (s noOutcomes) Put(ctx context.Context, key string, value any, ttl time.Duration) error {
	if strings.HasPrefix(key, outcomeKey("")) {
		return errors.New("db is down")
	}
	return s.Store.Put(ctx, key, value, ttl)
}

func TestCallbackOutcomeNotSaved(t *testing.T) {
	f := newPageFixture(t)
	f.s.flows = noOutcomes{f.s.flows}
	b := f.signedInAs(t, didA)
	f.startRedirect(t, b, f.slackReturning())

	res := b.step(vendorCallback)

	res.AssertStatus(http.StatusInternalServerError)
	require.NotContains(t, res.Body, "db is down")
}

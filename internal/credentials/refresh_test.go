package credentials_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
	"github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
	kvtestutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

const oldRefreshToken = "rt-old-5ecret-value"

var refreshNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

// refreshEnv is a fake provider and one database that any number of stores
// share, as pear instances do. Build it outside a synctest bubble: the
// database's goroutines live as long as the test.
type refreshEnv struct {
	t      *testing.T
	db     *gorm.DB
	sealer *encrypt.Sealer
	flows  keyval.EncryptedStore
	reg    *credentials.Registry
	fake   *credtest.FakeProvider
	conns  int

	// clock is the stores' time, refreshNow until advanced.
	mu    sync.Mutex
	clock time.Time
}

// newRefreshEnv is a refreshEnv on SQLite.
func newRefreshEnv(t *testing.T) *refreshEnv {
	t.Helper()
	return newRefreshEnvOn(t, testutil.NewDB(t, credentials.Models()))
}

func newRefreshEnvOn(t *testing.T, db *gorm.DB) *refreshEnv {
	t.Helper()
	fake := credtest.NewFake("fake", "api.example.com")
	reg, err := credentials.NewRegistry(fake)
	require.NoError(t, err)
	return &refreshEnv{
		t:      t,
		db:     db,
		sealer: encrypt.TestSealer(t),
		flows:  kvtestutil.NewEncrypted(t),
		reg:    reg,
		fake:   fake,
		clock:  refreshNow,
	}
}

func (e *refreshEnv) now() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clock
}

// advance moves the stores' clock on by d.
func (e *refreshEnv) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clock = e.clock.Add(d)
}

// store makes a store over the shared database, closed when t ends.
func (e *refreshEnv) store(t *testing.T, opts ...credentials.Option) *credentials.Store {
	t.Helper()
	opts = append([]credentials.Option{credentials.WithClock(e.now)}, opts...)
	s, err := credentials.NewStore(e.db, e.sealer, e.flows, e.reg, opts...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	return s
}

// conn inserts an org connection whose access token expires in expiresIn.
func (e *refreshEnv) conn(s *credentials.Store, expiresIn time.Duration) credentials.ConnectionID {
	e.t.Helper()
	c := credentials.Credential{Data: []byte(oldRefreshToken)}
	if expiresIn != 0 {
		c.ExpiresAt = refreshNow.Add(expiresIn)
	}
	e.conns++
	name := fmt.Sprintf("c%d", e.conns)
	id, err := s.InsertConnection(e.t.Context(), orgA, "", "fake", "", name, nil, c)
	require.NoError(e.t, err)
	return id
}

// refreshFailedEvent returns the connection's one refresh_failed event.
func refreshFailedEvent(
	t *testing.T,
	s *credentials.Store,
	id credentials.ConnectionID,
) credentials.Event {
	t.Helper()
	evs, err := s.ListEvents(t.Context(), orgA, id, 0, time.Time{})
	require.NoError(t, err)
	var found []credentials.Event
	for _, ev := range evs {
		if ev.Action == "refresh_failed" {
			found = append(found, ev)
		}
	}
	require.Len(t, found, 1)
	return found[0]
}

func newCredential(src credentials.Source) (credentials.Credential, error) {
	return credentials.Credential{
		Data:      []byte("new:" + string(src.Credential.Data)),
		ExpiresAt: refreshNow.Add(time.Hour),
	}, nil
}

func (e *refreshEnv) setLease(id credentials.ConnectionID, owner string, until time.Time) {
	e.t.Helper()
	require.NoError(e.t, e.db.Table("credential_connections").Where("id = ?", id).
		UpdateColumns(map[string]any{"lease_owner": owner, "lease_until": until.UTC()}).Error)
}

func TestFreshSkipsWhenNotDue(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = newCredential
	s := e.store(t)

	for name, expiresIn := range map[string]time.Duration{
		"far":       time.Hour,
		"no expiry": 0,
	} {
		t.Run(name, func(t *testing.T) {
			id := e.conn(s, expiresIn)
			_, src, err := s.Fresh(t.Context(), orgA, id, false)
			require.NoError(t, err)
			require.Equal(t, oldRefreshToken, string(src.Credential.Data))
		})
	}
	require.Zero(t, e.fake.RefreshCalls.Load())
}

func TestFreshNotRefresherLoadsSource(t *testing.T) {
	reg, err := credentials.NewRegistry(bareProvider{})
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg, credentials.WithClock(func() time.Time { return refreshNow }))
	id, err := s.InsertConnection(t.Context(), orgA, "", "bare", "", "c", nil,
		credentials.Credential{Data: []byte("x"), ExpiresAt: refreshNow.Add(-time.Hour)})
	require.NoError(t, err)

	_, src, err := s.Fresh(t.Context(), orgA, id, true)
	require.NoError(t, err)
	require.Equal(t, "x", string(src.Credential.Data))
}

func TestFreshRefreshesWithinMargin(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = newCredential
	s := e.store(t)
	id := e.conn(s, time.Minute)

	_, src, err := s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	require.Equal(t, "new:"+oldRefreshToken, string(src.Credential.Data))
	require.EqualValues(t, 1, e.fake.RefreshCalls.Load())

	// The new credential is stored and the lease released.
	_, src, err = s.LoadSource(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Equal(t, "new:"+oldRefreshToken, string(src.Credential.Data))
	var row struct {
		LeaseOwner string
		LeaseUntil *time.Time
	}
	require.NoError(t, e.db.Table("credential_connections").Where("id = ?", id).Take(&row).Error)
	require.Empty(t, row.LeaseOwner)
	require.Nil(t, row.LeaseUntil)

	// Fresh now, so no second refresh.
	_, _, err = s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	require.EqualValues(t, 1, e.fake.RefreshCalls.Load())
}

func TestFreshMarginOption(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = newCredential
	s := e.store(t, credentials.WithRefreshMargin(2*time.Hour))
	id := e.conn(s, time.Hour)

	_, _, err := s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	require.EqualValues(t, 1, e.fake.RefreshCalls.Load())
}

func TestFreshForceRefreshes(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = newCredential
	s := e.store(t)
	id := e.conn(s, time.Hour)

	_, src, err := s.Fresh(t.Context(), orgA, id, true)
	require.NoError(t, err)
	require.Equal(t, "new:"+oldRefreshToken, string(src.Credential.Data))
	require.EqualValues(t, 1, e.fake.RefreshCalls.Load())
}

// TestConcurrentRefreshSingleCall runs two stores, as two pear instances,
// over one database, each with ten callers. In a synctest bubble the slow
// refresh keeps every other caller waiting on it.
func TestConcurrentRefreshSingleCall(t *testing.T) {
	e := newRefreshEnv(t)
	synctest.Test(t, func(t *testing.T) {
		e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
			// A rotating refresh token: only the first redemption succeeds.
			if string(src.Credential.Data) != oldRefreshToken {
				return credentials.Credential{}, fmt.Errorf(
					"%w: reused",
					credentials.ErrReauthRequired,
				)
			}
			time.Sleep(2 * time.Second)
			return newCredential(src)
		}
		stores := []*credentials.Store{e.store(t), e.store(t)}
		id := e.conn(stores[0], time.Minute)

		var wg sync.WaitGroup
		got := make(chan string, 20)
		errs := make(chan error, 20)
		for _, s := range stores {
			for range 10 {
				wg.Go(func() {
					_, src, err := s.Fresh(t.Context(), orgA, id, false)
					if err != nil {
						errs <- err
						return
					}
					got <- string(src.Credential.Data)
				})
			}
		}
		wg.Wait()
		close(got)
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		n := 0
		for data := range got {
			require.Equal(t, "new:"+oldRefreshToken, data)
			n++
		}
		require.Equal(t, 20, n)
		require.EqualValues(t, 1, e.fake.RefreshCalls.Load())
	})
}

func testLeaseLapsedIsRetaken(t *testing.T, e *refreshEnv) {
	e.fake.RefreshFunc = newCredential
	s := e.store(t)
	id := e.conn(s, time.Minute)
	e.setLease(id, "another-instance", refreshNow.Add(-time.Second))

	_, src, err := s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	require.Equal(t, "new:"+oldRefreshToken, string(src.Credential.Data))
	require.EqualValues(t, 1, e.fake.RefreshCalls.Load())
}

func TestLeaseHeldWaitsForHolder(t *testing.T) {
	e := newRefreshEnv(t)
	synctest.Test(t, func(t *testing.T) {
		e.fake.RefreshFunc = newCredential
		s, holder := e.store(t), e.store(t)
		id := e.conn(s, time.Minute)
		e.setLease(id, "another-instance", refreshNow.Add(30*time.Second))

		go func() {
			// The holder stores its result and releases the lease.
			time.Sleep(time.Second)
			if err := holder.SaveCredential(context.Background(), id, credentials.Credential{
				Data: []byte("theirs"), ExpiresAt: refreshNow.Add(time.Hour),
			}); err != nil {
				t.Error(err)
			}
			if err := e.db.Table("credential_connections").Where("id = ?", id).
				UpdateColumns(map[string]any{"lease_owner": "", "lease_until": nil}).
				Error; err != nil {
				t.Error(err)
			}
		}()

		_, src, err := s.Fresh(t.Context(), orgA, id, false)
		require.NoError(t, err)
		require.Equal(t, "theirs", string(src.Credential.Data))
		require.Zero(t, e.fake.RefreshCalls.Load())
	})
}

func TestLeaseWaitTimeoutReturnsUnexpired(t *testing.T) {
	e := newRefreshEnv(t)
	synctest.Test(t, func(t *testing.T) {
		e.fake.RefreshFunc = newCredential
		s := e.store(t)

		id := e.conn(s, time.Minute)
		e.setLease(id, "another-instance", refreshNow.Add(30*time.Second))
		_, src, err := s.Fresh(t.Context(), orgA, id, false)
		require.NoError(t, err)
		require.Equal(t, oldRefreshToken, string(src.Credential.Data))

		expired := e.conn(s, -time.Minute)
		e.setLease(expired, "another-instance", refreshNow.Add(30*time.Second))
		_, _, err = s.Fresh(t.Context(), orgA, expired, false)
		require.Error(t, err)
		require.Zero(t, e.fake.RefreshCalls.Load())
	})
}

func testLeaseLostDiscardsResult(t *testing.T, e *refreshEnv) {
	s, other := e.store(t), e.store(t)
	id := e.conn(s, time.Minute)
	e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		// Our lease lapses mid-refresh; another instance takes it and stores
		// a newer credential.
		e.setLease(id, "another-instance", refreshNow.Add(30*time.Second))
		if err := other.SaveCredential(context.Background(), id, credentials.Credential{
			Data: []byte("theirs"), ExpiresAt: refreshNow.Add(time.Hour),
		}); err != nil {
			return credentials.Credential{}, err
		}
		return newCredential(src)
	}

	_, src, err := s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	require.Equal(t, "theirs", string(src.Credential.Data))
	_, src, err = s.LoadSource(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Equal(t, "theirs", string(src.Credential.Data))
}

func TestInvalidGrantSetsNeedsReauth(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = func(credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{}, fmt.Errorf("oauth2: %w", credentials.ErrReauthRequired)
	}
	s := e.store(t)
	id := e.conn(s, time.Minute)
	require.NoError(t, s.Grant(t.Context(), orgA, id, credentials.ConsumerMCPGateway,
		[]credentials.Action{credentials.ActionProxy}, alice))

	_, _, err := s.Fresh(t.Context(), orgA, id, false)
	require.ErrorIs(t, err, credentials.ErrDenied)

	c, err := s.GetConnection(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Equal(t, credentials.StatusNeedsReauth, c.Status)
	grants, err := s.ListGrants(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Len(t, grants, 1)

	require.Equal(t, "invalid_grant", refreshFailedEvent(t, s, id).Detail)
}

func TestTransientFailureKeepsUsableToken(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = func(credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{}, errors.New("connection reset")
	}
	s := e.store(t)
	id := e.conn(s, time.Minute)

	_, src, err := s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	require.Equal(t, oldRefreshToken, string(src.Credential.Data))

	c, err := s.GetConnection(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Equal(t, credentials.StatusActive, c.Status)
	require.Equal(t, "transient", c.LastRefreshError)
	require.Equal(t, "transient", refreshFailedEvent(t, s, id).Detail)
}

func TestTransientFailureAfterExpiryErrors(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = func(credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{}, errors.New("connection reset")
	}
	s := e.store(t)
	id := e.conn(s, -time.Minute)

	_, _, err := s.Fresh(t.Context(), orgA, id, false)
	require.Error(t, err)
	require.NotErrorIs(t, err, credentials.ErrDenied)
	c, err := s.GetConnection(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Equal(t, credentials.StatusActive, c.Status)
}

func TestRefreshErrorHasNoSecret(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{}, fmt.Errorf(
			"refresh_token=%s rejected",
			src.Credential.Data,
		)
	}
	s := e.store(t)
	id := e.conn(s, -time.Minute)

	_, _, err := s.Fresh(t.Context(), orgA, id, false)
	require.Error(t, err)
	require.NotContains(t, err.Error(), oldRefreshToken)

	c, err := s.GetConnection(t.Context(), orgA, id)
	require.NoError(t, err)
	require.NotEmpty(t, c.LastRefreshError)
	require.NotContains(t, c.LastRefreshError, oldRefreshToken)
	require.NotContains(t, refreshFailedEvent(t, s, id).Detail, oldRefreshToken)
}

func TestRefreshErrorRecordsOAuthCode(t *testing.T) {
	e := newRefreshEnv(t)
	e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{}, &oauth2.RetrieveError{
			ErrorCode:        "temporarily_unavailable",
			ErrorDescription: "token " + string(src.Credential.Data),
			Body:             src.Credential.Data,
		}
	}
	s := e.store(t)
	id := e.conn(s, time.Minute)

	_, _, err := s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	c, err := s.GetConnection(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Equal(t, "oauth2:temporarily_unavailable", c.LastRefreshError)
}

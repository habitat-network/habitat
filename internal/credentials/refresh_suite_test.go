package credentials_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
)

// refreshSuite is the refresh behaviour that rests on the lease and on time
// comparisons in SQL, so it runs on both SQLite and Postgres. Its tests use
// no synctest bubble: Postgres connections opened in one cannot be closed
// outside it.
var refreshSuite = map[string]func(*testing.T, *refreshEnv){
	"concurrent refresh calls the source once": testConcurrentRefreshAcrossStores,
	"lapsed lease is retaken":                  testLeaseLapsedIsRetaken,
	"lost lease discards the result":           testLeaseLostDiscardsResult,
	"transient failure backs off":              testTransientFailureBacksOff,
	"idle refresh with a non-UTC expiry":       testRefreshIdleNonUTCExpiry,
	"lease is per attempt":                     testLeasePerAttempt,
	"reconnect during refresh":                 testReconnectDuringRefresh,
	"delete during refresh":                    testDeleteDuringRefresh,
	"re-encrypt during refresh":                testReencryptDuringRefresh,
}

func TestRefreshSQLite(t *testing.T) {
	for name, test := range refreshSuite {
		t.Run(name, func(t *testing.T) { test(t, newRefreshEnv(t)) })
	}
}

func TestRefreshPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Postgres")
	}
	for name, test := range refreshSuite {
		t.Run(name, func(t *testing.T) {
			d := keyvaltest.NewDB(t)
			require.NoError(t, db.Migrate(t.Context(), d, nil, credentials.Models()))
			test(t, newRefreshEnvOn(t, d))
		})
	}
}

// testConcurrentRefreshAcrossStores is TestConcurrentRefreshSingleCall in
// real time: the refresh blocks until the source has been called, then every
// caller on both stores gets its result.
func testConcurrentRefreshAcrossStores(t *testing.T, e *refreshEnv) {
	release := make(chan struct{})
	e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		// A rotating refresh token: only the first redemption succeeds.
		if string(src.Credential.Data) != oldRefreshToken {
			return credentials.Credential{}, fmt.Errorf("%w: reused", credentials.ErrReauthRequired)
		}
		<-release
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
	require.Eventually(t, func() bool { return e.fake.RefreshCalls.Load() == 1 },
		10*time.Second, 10*time.Millisecond)
	close(release)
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
}

func storedData(t *testing.T, s *credentials.Store, id credentials.ConnectionID) string {
	t.Helper()
	_, src, err := s.LoadSource(t.Context(), orgA, id)
	require.NoError(t, err)
	return string(src.Credential.Data)
}

// After a transient failure no store calls the source again until a
// cooldown, doubling with each failure, has passed; meanwhile the old token
// is used while it lasts.
func testTransientFailureBacksOff(t *testing.T, e *refreshEnv) {
	e.fake.RefreshFunc = func(credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{}, errors.New("connection reset")
	}
	s, other := e.store(t), e.store(t)
	id := e.conn(s, 2*time.Minute)
	fresh := func(s *credentials.Store, force bool) (string, error) {
		_, src, err := s.Fresh(t.Context(), orgA, id, force)
		return string(src.Credential.Data), err
	}

	got, err := fresh(s, false)
	require.NoError(t, err)
	require.Equal(t, oldRefreshToken, got)
	require.EqualValues(t, 1, e.fake.RefreshCalls.Load())

	// Cooling down for 30s, on every store, forced or not.
	got, err = fresh(s, false)
	require.NoError(t, err)
	require.Equal(t, oldRefreshToken, got)
	_, err = fresh(other, true)
	require.NoError(t, err)
	require.EqualValues(t, 1, e.fake.RefreshCalls.Load())

	e.advance(31 * time.Second)
	_, err = fresh(s, false)
	require.NoError(t, err)
	require.EqualValues(t, 2, e.fake.RefreshCalls.Load())

	// The second failure cools down for 60s.
	e.advance(31 * time.Second)
	_, err = fresh(s, false)
	require.NoError(t, err)
	require.EqualValues(t, 2, e.fake.RefreshCalls.Load())
	e.advance(30 * time.Second)
	_, err = fresh(s, false)
	require.NoError(t, err)
	require.EqualValues(t, 3, e.fake.RefreshCalls.Load())

	// Expired while cooling down: an error, without calling the source.
	e.advance(60 * time.Second)
	_, err = fresh(s, false)
	require.Error(t, err)
	require.NotContains(t, err.Error(), oldRefreshToken)
	require.EqualValues(t, 3, e.fake.RefreshCalls.Load())

	// Once the cooldown ends, a success clears it.
	e.fake.RefreshFunc = newCredential
	e.advance(time.Minute)
	got, err = fresh(s, false)
	require.NoError(t, err)
	require.Equal(t, "new:"+oldRefreshToken, got)
	var row struct {
		RefreshFailures int
		RefreshRetryAt  *time.Time
	}
	require.NoError(t, e.db.Table("credential_connections").Where("id = ?", id).Take(&row).Error)
	require.Zero(t, row.RefreshFailures)
	require.Nil(t, row.RefreshRetryAt)
}

// Expiries are compared in SQL whatever zone the provider gave them in.
func testRefreshIdleNonUTCExpiry(t *testing.T, e *refreshEnv) {
	e.fake.RefreshFunc = newCredential
	s := e.store(t)
	west := time.FixedZone("west", -8*60*60)
	east := time.FixedZone("east", 9*60*60)
	far, err := s.InsertConnection(t.Context(), orgA, "", "fake.example", "", "far", nil,
		credentials.Credential{
			Data: []byte(oldRefreshToken), ExpiresAt: refreshNow.Add(3 * time.Hour).In(west),
		})
	require.NoError(t, err)
	soon, err := s.InsertConnection(t.Context(), orgA, "", "fake.example", "", "soon", nil,
		credentials.Credential{
			Data: []byte(oldRefreshToken), ExpiresAt: refreshNow.Add(2 * time.Minute).In(east),
		})
	require.NoError(t, err)

	refreshed, err := s.RefreshIdle(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, refreshed)
	require.Equal(t, oldRefreshToken, storedData(t, s, far))
	require.Equal(t, "new:"+oldRefreshToken, storedData(t, s, soon))
}

// A refresh whose lease a reconnect cleared cannot write under the lease a
// later attempt of the same store then took.
func testLeasePerAttempt(t *testing.T, e *refreshEnv) {
	s := e.store(t)
	id := e.conn(s, time.Minute)
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	innerDone := make(chan error, 1)
	e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		if calls.Add(1) > 1 {
			// The second attempt, holding the lease, waits for the first
			// to finish.
			close(entered)
			<-release
			return credentials.Credential{
				Data: []byte(
					"inner:" + string(src.Credential.Data),
				),
				ExpiresAt: refreshNow.Add(time.Hour),
			}, nil
		}
		// A reconnect stores a new credential and clears the lease...
		if err := s.SaveCredential(context.Background(), id, credentials.Credential{
			Data: []byte("reconnected"), ExpiresAt: refreshNow.Add(time.Hour),
		}); err != nil {
			return credentials.Credential{}, err
		}
		if err := e.db.Table("credential_connections").Where("id = ?", id).
			UpdateColumns(map[string]any{"lease_owner": "", "lease_until": nil}).Error; err != nil {
			return credentials.Credential{}, err
		}
		// ...and a forced refresh in this store takes the lease.
		go func() {
			_, _, err := s.Fresh(context.Background(), orgA, id, true)
			innerDone <- err
		}()
		<-entered
		return credentials.Credential{
			Data:      []byte("outer"),
			ExpiresAt: refreshNow.Add(time.Hour),
		}, nil
	}

	_, src, err := s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	require.Equal(t, "reconnected", string(src.Credential.Data))
	close(release)
	require.NoError(t, <-innerDone)
	require.Equal(t, "inner:reconnected", storedData(t, s, id))
}

// A reconnect while a refresh holds the lease wins: the refresh's result,
// made from the replaced credential, is discarded.
func testReconnectDuringRefresh(t *testing.T, e *refreshEnv) {
	s := e.store(t)
	id := e.conn(s, time.Minute)
	e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		if _, err := s.ConnectWithForm(context.Background(), credentials.ConnectInput{
			Org: orgA, Provider: "fake.example", Reconnect: id, Actor: alice,
		}, map[string]string{"token": "reconnected"}); err != nil {
			return credentials.Credential{}, err
		}
		return newCredential(src)
	}

	_, src, err := s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	require.Equal(t, "reconnected", string(src.Credential.Data))
	require.Equal(t, "reconnected", storedData(t, s, id))
	c, err := s.GetConnection(t.Context(), orgA, id)
	require.NoError(t, err)
	require.Equal(t, credentials.StatusActive, c.Status)
}

// A connection deleted while it refreshes stays deleted.
func testDeleteDuringRefresh(t *testing.T, e *refreshEnv) {
	s := e.store(t)
	id := e.conn(s, time.Minute)
	e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		if err := s.DeleteConnection(context.Background(), orgA, id, alice); err != nil {
			return credentials.Credential{}, err
		}
		return newCredential(src)
	}

	_, _, err := s.Fresh(t.Context(), orgA, id, false)
	require.ErrorIs(t, err, credentials.ErrNotFound)
	_, err = s.GetConnection(t.Context(), orgA, id)
	require.ErrorIs(t, err, credentials.ErrNotFound)
}

// Re-sealing a credential while it refreshes keeps the refreshed one.
func testReencryptDuringRefresh(t *testing.T, e *refreshEnv) {
	k, err := encrypt.GenerateKeyset()
	require.NoError(t, err)
	e.sealer, err = encrypt.NewSealer(k)
	require.NoError(t, err)
	s := e.store(t)
	rotatedKeyset, err := encrypt.RotateKeyset(k)
	require.NoError(t, err)
	rotatedSealer, err := encrypt.NewSealer(rotatedKeyset)
	require.NoError(t, err)
	rotated, err := credentials.NewStore(e.db, rotatedSealer, e.flows, e.reg,
		credentials.WithClock(e.now))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, rotated.Close()) })

	id := e.conn(s, time.Minute)
	e.fake.RefreshFunc = func(src credentials.Source) (credentials.Credential, error) {
		n, err := rotated.Reencrypt(context.Background())
		if err != nil {
			return credentials.Credential{}, err
		}
		if n != 1 {
			return credentials.Credential{}, errors.New("re-encrypt did not rewrite the credential")
		}
		return newCredential(src)
	}

	_, src, err := s.Fresh(t.Context(), orgA, id, false)
	require.NoError(t, err)
	require.Equal(t, "new:"+oldRefreshToken, string(src.Credential.Data))
	require.Equal(t, "new:"+oldRefreshToken, storedData(t, rotated, id))
}

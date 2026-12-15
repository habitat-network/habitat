package bridge_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
)

// shareFence checks the fence as a job's does: a share lock on the
// connection's row, held to the end of the writing transaction. When meet is
// set, the check waits there for the other writer to hold its share lock too.
type shareFence struct {
	id   bridge.ConnectionID
	meet *sync.WaitGroup
}

func (f shareFence) Check(ctx context.Context, tx *gorm.DB) error {
	var row bridge.Connection
	err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "SHARE"}).
		Select("id").Where("id = ?", f.id).Take(&row).Error
	if err != nil {
		return err
	}
	if f.meet != nil {
		f.meet.Done()
		done := make(chan struct{})
		go func() { f.meet.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	return nil
}

type token struct{ Access, Refresh string }

func TestSetTwiceInOneJob(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	k := env.KitFor(env.Conn, shareFence{id: env.Conn.ID})
	require.NoError(t, k.Credentials().Set(ctx, token{Access: "a1"}))
	require.NoError(t, k.Credentials().Set(ctx, token{Access: "a2"}))
	var got token
	require.NoError(t, k.Credentials().Get(ctx, &got))
	require.Equal(t, "a2", got.Access)

	// Two sets at once, each holding its fence's share lock when the other's
	// begins, must not wait on each other's lock.
	var meet sync.WaitGroup
	meet.Add(2)
	k = env.KitFor(env.Conn, shareFence{id: env.Conn.ID, meet: &meet})
	errs := make(chan error, 2)
	for _, v := range []string{"b1", "b2"} {
		go func() { errs <- k.Credentials().Set(ctx, token{Access: v}) }()
	}
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
}

func TestRefreshFromValidatePersists(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	require.NoError(t, env.Kit().Credentials().Set(ctx, token{Access: "old", Refresh: "r1"}))

	// A Validate kit is read-only: every fenced write fails, a refresh stores.
	env.CloseFence()
	k := env.Kit()
	require.ErrorIs(t, k.Credentials().Set(ctx, token{Access: "x"}), bridge.ErrFenced)

	var got token
	err := k.Credentials().Refresh(ctx, &got,
		func(_ context.Context, current []byte) (any, error) {
			require.NotEmpty(t, current)
			return token{Access: "new", Refresh: "r2"}, nil
		})
	require.NoError(t, err)
	require.Equal(t, token{Access: "new", Refresh: "r2"}, got)

	var stored token
	require.NoError(t, k.Credentials().Get(ctx, &stored))
	require.Equal(t, got, stored)
}

func TestRefreshReadsCurrentIntoOut(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	k := env.Kit()
	require.NoError(t, k.Credentials().Set(ctx, token{Access: "old", Refresh: "r1"}))
	var got token
	err := k.Credentials().Refresh(ctx, &got,
		func(context.Context, []byte) (any, error) {
			require.Equal(
				t,
				token{Access: "old", Refresh: "r1"},
				got,
				"out holds the current value",
			)
			return token{Access: got.Access + "+", Refresh: "r2"}, nil
		})
	require.NoError(t, err)
	require.Equal(t, token{Access: "old+", Refresh: "r2"}, got)
}

func TestRefreshRaceKeepsWinner(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	k := env.Kit()
	require.NoError(t, k.Credentials().Set(ctx, token{Access: "old"}))

	var got token
	err := k.Credentials().Refresh(ctx, &got,
		func(ctx context.Context, _ []byte) (any, error) {
			// Another job refreshes while this one calls the source.
			other := env.KitFor(env.Conn, &bridgetest.Fence{})
			require.NoError(t, other.Credentials().Set(ctx, token{Access: "winner"}))
			return token{Access: "loser"}, nil
		})
	require.NoError(t, err)
	require.Equal(t, "winner", got.Access)
	var stored token
	require.NoError(t, k.Credentials().Get(ctx, &stored))
	require.Equal(t, "winner", stored.Access)
}

func TestRefreshNeverStoresForARemovedConnection(t *testing.T) {
	tests := []struct {
		name   string
		remove func(t *testing.T, env *bridgetest.Env)
		want   error
	}{
		{"suspended as removed", func(t *testing.T, env *bridgetest.Env) {
			require.NoError(t, env.DB.Model(&bridge.Connection{}).Where("id = ?", env.Conn.ID).
				Updates(map[string]any{
					"suspended": true, "suspend_reason": bridge.SuspendReasonRemoved,
				}).Error)
		}, bridge.ErrConnectionRemoved},
		{"row deleted", func(t *testing.T, env *bridgetest.Env) {
			require.NoError(t, env.DB.Delete(&bridge.Connection{}, "id = ?", env.Conn.ID).Error)
		}, bridge.ErrConnectionNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := bridgetest.NewEnv(t)
			ctx := t.Context()
			k := env.Kit()
			require.NoError(t, k.Credentials().Set(ctx, token{Access: "old"}))
			before := storedCredentials(t, env)

			var got token
			err := k.Credentials().Refresh(ctx, &got,
				func(context.Context, []byte) (any, error) {
					tt.remove(t, env)
					return token{Access: "new"}, nil
				})
			require.ErrorIs(t, err, tt.want)
			if tt.want == bridge.ErrConnectionRemoved {
				require.Equal(t, before, storedCredentials(t, env), "nothing stored")
			}
		})
	}
}

func TestRefreshErrors(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	k := env.Kit()
	var got token
	never := func(context.Context, []byte) (any, error) {
		t.Fatal("refresh called")
		return nil, nil
	}
	require.ErrorIs(t, k.Credentials().Refresh(ctx, &got, never), bridge.ErrNoCredentials)

	require.NoError(t, k.Credentials().Set(ctx, token{Access: "old"}))
	before := storedCredentials(t, env)
	boom := errors.New("source said no")
	err := k.Credentials().Refresh(ctx, &got,
		func(context.Context, []byte) (any, error) { return nil, boom })
	require.ErrorIs(t, err, boom)
	require.Equal(t, before, storedCredentials(t, env))
}

func storedCredentials(t *testing.T, env *bridgetest.Env) []byte {
	t.Helper()
	var conn bridge.Connection
	require.NoError(t, env.DB.Where("id = ?", env.Conn.ID).Take(&conn).Error)
	return conn.CredentialsEnc
}

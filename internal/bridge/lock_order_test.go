package bridge_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestGrantRowsLockedBeforeGroupOrRepo pins the one lock order every path
// that revokes a grant follows: the connection's ledger rows in
// bridge_grants first, then the group's membership lock or a space's repo
// lock. RevokeMemberGrants locks a grant row and then takes the group or
// repo lock; a path taking them the other way round would deadlock with it.
//
// Each case holds the grant rows the path needs in another transaction, lets
// the path run until it waits for them, and checks it holds no advisory
// lock and has written no table but the bridge's own by then. Postgres only:
// SQLite serializes whole transactions.
func TestGrantRowsLockedBeforeGroupOrRepo(t *testing.T) {
	type setup struct {
		where string
		args  []any
		run   func(ctx context.Context) error
	}
	cases := map[string]func(t *testing.T, env *bridgetest.Env) setup{
		"Roles.Unassign": func(t *testing.T, env *bridgetest.Env) setup {
			k := env.Kit()
			role := assignedRole(t, env)
			return setup{
				where: "target = ?", args: []any{role},
				run: func(ctx context.Context) error {
					return k.Roles().Unassign(ctx, env.Ana.DID, role)
				},
			}
		},
		"Roles.Delete": func(t *testing.T, env *bridgetest.Env) setup {
			k := env.Kit()
			role := assignedRole(t, env)
			return setup{
				where: "target = ?", args: []any{role},
				run: func(ctx context.Context) error { return k.Roles().Delete(ctx, role) },
			}
		},
		"Spaces.Delete": func(t *testing.T, env *bridgetest.Env) setup {
			k := env.Kit()
			space := grantedSpace(t, env)
			return setup{
				where: "target = ?", args: []any{string(space)},
				run: func(ctx context.Context) error { return k.Spaces().Delete(ctx, space) },
			}
		},
		"Spaces.SetPolicy kind change": func(t *testing.T, env *bridgetest.Env) setup {
			k := env.Kit()
			space := grantedSpace(t, env)
			return setup{
				where: "target = ?", args: []any{string(space)},
				run: func(ctx context.Context) error {
					return k.Spaces().SetPolicy(ctx, space,
						spaces.Policy{Type: spaces.PolicyPersonalSpace})
				},
			}
		},
		"Spaces.SetPolicy memberspace to atgrp": func(t *testing.T, env *bridgetest.Env) setup {
			k := env.Kit()
			space := grantedSpace(t, env)
			role := assignedRole(t, env)
			return setup{
				where: "target = ?", args: []any{string(space)},
				run: func(ctx context.Context) error {
					return k.Spaces().SetPolicy(ctx, space, spaces.Policy{
						Type:   spaces.PolicyAtgrp,
						Grants: []spaces.AtgrpGrant{{Role: role, Read: true}},
					})
				},
			}
		},
		"RevokeMemberGrants": func(t *testing.T, env *bridgetest.Env) setup {
			grantedSpace(t, env)
			return setup{
				where: "member = ?", args: []any{env.Ana.DID},
				run: func(ctx context.Context) error {
					return env.Store.RevokeMemberGrants(ctx, env.Deps, env.Group, env.Ana.DID)
				},
			}
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			env := bridgetest.NewEnv(t)
			if env.DB.Name() != "postgres" {
				t.Skip("lock order is observable on Postgres only")
			}
			ctx := t.Context()
			s := build(t, env)

			holder := env.DB.WithContext(ctx).Begin()
			require.NoError(t, holder.Error)
			defer holder.Rollback()
			var held []bridge.Grant
			require.NoError(t, holder.Raw(
				"SELECT * FROM bridge_grants WHERE "+s.where+" FOR UPDATE", s.args...,
			).Scan(&held).Error)
			require.NotEmpty(t, held)

			done := make(chan error, 1)
			go func() { done <- s.run(ctx) }()
			pid := waitingBackend(t, env.DB)

			var taken []string
			require.NoError(t, env.DB.Raw(`
				SELECT l.locktype || ' ' || l.mode || ' ' || COALESCE(c.relname, '')
				FROM pg_locks l LEFT JOIN pg_class c ON c.oid = l.relation
				WHERE l.pid = ? AND l.granted AND (
					l.locktype = 'advisory' OR (
						l.locktype = 'relation' AND l.mode <> 'AccessShareLock'
						AND c.relname NOT LIKE 'bridge\_%'
						AND c.relname NOT LIKE 'idx\_bridge\_%'))`, pid).Scan(&taken).Error)
			require.Empty(t, taken,
				"waiting for the grant rows, the path holds no group or repo lock yet")

			require.NoError(t, holder.Rollback().Error)
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(20 * time.Second):
				t.Fatal("the path did not finish once the grant rows were free")
			}
		})
	}
}

// assignedRole returns a role of the connection that it gave Ana.
func assignedRole(t *testing.T, env *bridgetest.Env) string {
	t.Helper()
	k := env.Kit()
	role, err := k.Roles().Ensure(t.Context(), "team")
	require.NoError(t, err)
	require.NoError(t, k.Roles().Assign(t.Context(), resolve(t, k, env.Ana), role))
	return role
}

// grantedSpace returns a memberspace of the connection that Ana reads.
func grantedSpace(t *testing.T, env *bridgetest.Env) habitat_syntax.SpaceURI {
	t.Helper()
	k := env.Kit()
	space := createSpace(t, k, "locked", memberPolicy())
	require.NoError(t, k.Members(space).Put(t.Context(), []bridge.Member{resolve(t, k, env.Ana)}))
	return space
}

// waitingBackend returns the pid of the one other backend of db's database
// that waits for a lock, once there is one.
func waitingBackend(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var pid atomic.Int64
	require.Eventually(t, func() bool {
		var pids []int64
		err := db.Raw(`SELECT pid FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'
				AND pid <> pg_backend_pid()`).Scan(&pids).Error
		if err != nil || len(pids) != 1 {
			return false
		}
		pid.Store(pids[0])
		return true
	}, 20*time.Second, 20*time.Millisecond, "the path never waited for the grant rows")
	return pid.Load()
}

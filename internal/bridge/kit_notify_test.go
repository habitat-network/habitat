package bridge_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// failLastSpaceRowWrite makes the next update or delete of a bridge_spaces
// row fail while armed is true, as a crash at the end of a kit write would:
// everything before it in the transaction was written and is rolled back.
func failLastSpaceRowWrite(t *testing.T, db *gorm.DB, armed *bool) {
	t.Helper()
	fail := func(tx *gorm.DB) {
		if *armed && tx.Statement.Table == "bridge_spaces" {
			*armed = false
			_ = tx.AddError(errCrash)
		}
	}
	name := "test:crash:" + t.Name()
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register(name, fail))
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register(name, fail))
}

// notified counts what the environment's notifier has been told about space.
func notified(env *bridgetest.Env, space habitat_syntax.SpaceURI) (writes, deleted int) {
	for _, w := range env.Notifier.Writes {
		if w.Space == space {
			writes++
		}
	}
	for _, d := range env.Notifier.Deleted {
		if d == space {
			deleted++
		}
	}
	return writes, deleted
}

func TestKitSpacesCreateNotifiesOnlyOnCommit(t *testing.T) {
	env := bridgetest.NewEnv(t)
	uri := habitat_syntax.ConstructSpaceURI(
		env.Group, bridgetest.ChannelType, bridge.SpaceKey(env.Conn.ID, "general"))

	armed := false
	failLastSpaceRowWrite(t, env.DB, &armed)
	armed = true
	_, err := env.Kit().Spaces().Create(
		t.Context(), bridgetest.ChannelType, "general", memberPolicy(), info("general"))
	require.ErrorIs(t, err, errCrash)
	writes, deleted := notified(env, uri)
	require.Zero(t, writes, "a rolled-back create announces nothing")
	require.Zero(t, deleted)
	exists, err := env.Spaces.CheckSpaceExists(t.Context(), uri)
	require.NoError(t, err)
	require.False(t, exists)

	env.CloseFence()
	_, err = env.Kit().Spaces().Create(
		t.Context(), bridgetest.ChannelType, "general", memberPolicy(), info("general"))
	require.ErrorIs(t, err, bridge.ErrFenced)
	writes, _ = notified(env, uri)
	require.Zero(t, writes, "a fenced create announces nothing")

	env.Fence.Open()
	require.Equal(t, uri, createSpace(t, env.Kit(), "general", memberPolicy()))
	writes, deleted = notified(env, uri)
	require.Positive(t, writes, "a committed create announces its records")
	require.Zero(t, deleted)
}

func TestKitSpacesDeleteNotifiesOnlyOnCommit(t *testing.T) {
	env := bridgetest.NewEnv(t)
	uri := createSpace(t, env.Kit(), "general", memberPolicy())

	armed := false
	failLastSpaceRowWrite(t, env.DB, &armed)
	// The first bridge_spaces write of Delete marks the row deleting; let it
	// pass and fail the row's deletion, the transaction's last statement.
	var calls int
	require.NoError(t, env.DB.Callback().Update().After("gorm:update").
		Register("test:arm:"+t.Name(), func(tx *gorm.DB) {
			if tx.Statement.Table == "bridge_spaces" {
				calls++
				armed = calls == 1
			}
		}))
	err := env.Kit().Spaces().Delete(t.Context(), uri)
	require.ErrorIs(t, err, errCrash)
	_, deleted := notified(env, uri)
	require.Zero(t, deleted, "a rolled-back delete announces nothing")
	exists, err := env.Spaces.CheckSpaceExists(t.Context(), uri)
	require.NoError(t, err)
	require.True(t, exists, "and the space is still there")

	env.CloseFence()
	require.ErrorIs(t, env.Kit().Spaces().Delete(t.Context(), uri), bridge.ErrFenced)
	_, deleted = notified(env, uri)
	require.Zero(t, deleted, "a fenced delete announces nothing")

	env.Fence.Open()
	require.NoError(t, env.Kit().Spaces().Delete(t.Context(), uri))
	_, deleted = notified(env, uri)
	require.Equal(t, 1, deleted, "a committed delete announces it once")
}

func TestKitMembersPutNotifiesOnlyOnCommit(t *testing.T) {
	env := bridgetest.NewEnv(t)
	uri := createSpace(t, env.Kit(), "general", memberPolicy())
	ana := resolve(t, env.Kit(), env.Ana)
	before, _ := notified(env, uri)

	crashing := kitWithMembers(env, func(real bridge.MemberLists) bridge.MemberLists {
		return failingMembers{MemberLists: real, failPutAfter: true}
	})
	require.ErrorIs(t, crashing.Members(uri).Put(t.Context(), []bridge.Member{ana}), errCrash)
	writes, _ := notified(env, uri)
	require.Equal(t, before, writes, "a rolled-back grant announces nothing")

	env.CloseFence()
	require.ErrorIs(t, env.Kit().Members(uri).Put(t.Context(), []bridge.Member{ana}),
		bridge.ErrFenced)
	writes, _ = notified(env, uri)
	require.Equal(t, before, writes, "a fenced grant announces nothing")

	env.Fence.Open()
	require.NoError(t, env.Kit().Members(uri).Put(t.Context(), []bridge.Member{ana}))
	writes, _ = notified(env, uri)
	require.Equal(t, before+1, writes, "a committed grant announces its member record once")
}

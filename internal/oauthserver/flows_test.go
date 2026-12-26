package oauthserver

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

func newTestFlows(t *testing.T) *flowStore {
	t.Helper()
	return newFlowStore(keyval_testutil.New(t))
}

func TestFlowStoreBindAndOwns(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()

	require.False(t, f.owns(ctx, "k", "A"))
	require.NoError(t, f.bind(ctx, "k", "A"))
	require.True(t, f.owns(ctx, "k", "A"))
	require.False(t, f.owns(ctx, "k", "B"))

	require.NoError(t, f.bind(ctx, "k", "B"))
	require.False(t, f.owns(ctx, "k", "A"))
	require.True(t, f.owns(ctx, "k", "B"))
}

func TestFlowStoreTakeStepOnce(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()
	step := signInStep{Attempt: "a", Subject: "did:plc:abc"}

	require.NoError(t, f.saveStep(ctx, "r", "A", step))
	got, ok := f.step(ctx, "r", "A")
	require.True(t, ok)
	require.Equal(t, step, got)
	got, ok = f.takeStep(ctx, "r", "A")
	require.True(t, ok)
	require.Equal(t, step, got)

	_, ok = f.takeStep(ctx, "r", "A")
	require.False(t, ok)
	_, ok = f.step(ctx, "r", "A")
	require.False(t, ok)
}

func TestFlowStorePutBackStep(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()
	taken := signInStep{Attempt: "a", Subject: "did:plc:abc"}

	require.NoError(t, f.putBackStep(ctx, "r", "A", taken))
	got, ok := f.step(ctx, "r", "A")
	require.True(t, ok)
	require.Equal(t, taken, got)

	newer := signInStep{Attempt: "b", Subject: "did:plc:abc"}
	require.NoError(t, f.saveStep(ctx, "r", "A", newer))
	require.NoError(t, f.putBackStep(ctx, "r", "A", taken))
	got, ok = f.step(ctx, "r", "A")
	require.True(t, ok)
	require.Equal(t, newer, got)
}

func TestFlowStoreTakeStepRefusesOtherBrowser(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()
	step := signInStep{Attempt: "a", Subject: "did:plc:abc"}

	require.NoError(t, f.saveStep(ctx, "r", "A", step))
	_, ok := f.takeStep(ctx, "r", "B")
	require.False(t, ok)

	got, ok := f.takeStep(ctx, "r", "A")
	require.True(t, ok)
	require.Equal(t, step, got)
}

func TestFlowStoreParallelFlowsDoNotCollide(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()

	require.NoError(t, f.saveProof(ctx, "A", loginProof{RequestKey: "r1", Subject: "did:plc:one"}))
	require.NoError(t, f.saveProof(ctx, "A", loginProof{RequestKey: "r2", Subject: "did:plc:two"}))
	require.NoError(t, f.saveStep(ctx, "r1", "A", signInStep{Subject: "did:plc:one"}))
	require.NoError(t, f.saveStep(ctx, "r2", "A", signInStep{Subject: "did:plc:two"}))

	p1, ok := f.proof(ctx, "r1", "A")
	require.True(t, ok)
	require.EqualValues(t, "did:plc:one", p1.Subject)
	p2, ok := f.proof(ctx, "r2", "A")
	require.True(t, ok)
	require.EqualValues(t, "did:plc:two", p2.Subject)

	s2, ok := f.takeStep(ctx, "r2", "A")
	require.True(t, ok)
	require.EqualValues(t, "did:plc:two", s2.Subject)
	s1, ok := f.takeStep(ctx, "r1", "A")
	require.True(t, ok)
	require.EqualValues(t, "did:plc:one", s1.Subject)

	_, ok = f.proof(ctx, "r1", "B")
	require.False(t, ok)
}

func TestFlowStoreHintRoundTripAndOwnership(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()
	h := signInHint{Display: "alice.test", DID: "did:plc:abc"}

	require.NoError(t, f.saveHint(ctx, "k", "A", h))
	require.Equal(t, h, f.hint(ctx, "k", "A"))
	require.Equal(t, signInHint{}, f.hint(ctx, "k", "B"))
}

func TestFlowStoreZeroHintReplaces(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()

	require.NoError(t, f.saveHint(ctx, "k", "A", signInHint{Display: "alice.test"}))
	require.NoError(t, f.saveHint(ctx, "k", "A", signInHint{}))
	require.Equal(t, signInHint{}, f.hint(ctx, "k", "A"))
}

// failingGets is a keyval.Store whose reads fail, as when the database is
// unreachable.
type failingGets struct {
	keyval.Store
}

func (failingGets) Get(context.Context, string, any) error {
	return errors.New("database is down")
}

func (s failingGets) Namespace(ns string) keyval.Store {
	return failingGets{s.Store.Namespace(ns)}
}

func TestFlowStoreReadErrorFailsClosedAndLogs(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	kv := keyval_testutil.New(t)
	f := newFlowStore(failingGets{kv})
	require.NoError(t, f.bind(t.Context(), "k", "A"))

	require.False(t, f.owns(t.Context(), "k", "A"))
	require.Contains(t, logs.String(), "database is down")
}

func TestFlowStoreMissingFlowDoesNotLog(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	f := newTestFlows(t)

	require.False(t, f.owns(t.Context(), "k", "A"))
	require.Empty(t, logs.String())
}

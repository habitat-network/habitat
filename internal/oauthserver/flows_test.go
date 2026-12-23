package oauthserver

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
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

func TestFlowStoreTakeHopOnce(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()
	hop := loginHop{RequestKey: "r", Subject: "did:plc:abc"}

	require.NoError(t, f.saveHop(ctx, "s", "A", hop))
	got, ok := f.takeHop(ctx, "s", "A")
	require.True(t, ok)
	require.Equal(t, hop, got)

	_, ok = f.takeHop(ctx, "s", "A")
	require.False(t, ok)
}

func TestFlowStoreTakeHopRefusesOtherSession(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()
	hop := loginHop{RequestKey: "r", Subject: "did:plc:abc"}

	require.NoError(t, f.saveHop(ctx, "s", "A", hop))
	_, ok := f.takeHop(ctx, "s", "B")
	require.False(t, ok)

	got, ok := f.takeHop(ctx, "s", "A")
	require.True(t, ok)
	require.Equal(t, hop, got)
}

func TestFlowStoreTakeHopRefusesEmptySubject(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()

	require.NoError(t, f.saveHop(ctx, "s", "A", loginHop{RequestKey: "r"}))
	_, ok := f.takeHop(ctx, "s", "A")
	require.False(t, ok)
}

func TestFlowStoreParallelFlowsDoNotCollide(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()

	require.NoError(t, f.saveProof(ctx, "A", loginProof{RequestKey: "r1", Subject: "did:plc:one"}))
	require.NoError(t, f.saveProof(ctx, "A", loginProof{RequestKey: "r2", Subject: "did:plc:two"}))
	require.NoError(
		t,
		f.saveHop(ctx, "s1", "A", loginHop{RequestKey: "r1", Subject: "did:plc:one"}),
	)
	require.NoError(
		t,
		f.saveHop(ctx, "s2", "A", loginHop{RequestKey: "r2", Subject: "did:plc:two"}),
	)

	p1, ok := f.proof(ctx, "r1", "A")
	require.True(t, ok)
	require.EqualValues(t, "did:plc:one", p1.Subject)
	p2, ok := f.proof(ctx, "r2", "A")
	require.True(t, ok)
	require.EqualValues(t, "did:plc:two", p2.Subject)

	h2, ok := f.takeHop(ctx, "s2", "A")
	require.True(t, ok)
	require.Equal(t, "r2", h2.RequestKey)
	h1, ok := f.takeHop(ctx, "s1", "A")
	require.True(t, ok)
	require.Equal(t, "r1", h1.RequestKey)

	_, ok = f.proof(ctx, "r1", "B")
	require.False(t, ok)
}

func TestFlowStoreSaveHopNeedsState(t *testing.T) {
	f := newTestFlows(t)
	require.Error(t, f.saveHop(t.Context(), "", "A", loginHop{Subject: "did:plc:abc"}))
}

func TestFlowStoreHintRoundTripAndOwnership(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()
	h := signInHint{Display: "alice.test", DID: "did:plc:abc", Fixed: true}

	require.NoError(t, f.saveHint(ctx, "k", "A", h))
	require.Equal(t, h, f.hint(ctx, "k", "A"))
	require.Equal(t, signInHint{}, f.hint(ctx, "k", "B"))
}

func TestFlowStoreZeroHintDeletes(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()

	require.NoError(t, f.saveHint(ctx, "k", "A", signInHint{Display: "alice.test"}))
	require.NoError(t, f.saveHint(ctx, "k", "A", signInHint{}))
	require.Equal(t, signInHint{}, f.hint(ctx, "k", "A"))

	// Clearing a hint that was never saved is not an error.
	require.NoError(t, f.saveHint(ctx, "none", "A", signInHint{}))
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

func TestFlowStoreCredentialResult(t *testing.T) {
	f := newTestFlows(t)
	ctx := t.Context()
	flow := credentialFlow{
		Provider: "slack.com",
		Page:     &pageFlow{Person: "did:plc:abc", Org: "did:plc:org"},
	}
	require.Error(t, f.saveCredentialFlow(ctx, "A", "", flow))
	require.NoError(t, f.saveCredentialFlow(ctx, "A", "s", flow))
	first, ok := f.credentialState(ctx, "A", "s")
	require.True(t, ok)
	require.False(t, first.Used)

	require.Nil(t, first.Page.Outcome)
	outcome := pageOutcome{Connection: "c1", Provider: "slack.com"}
	require.Error(t, f.setCredentialResult(ctx, "B", "s", pageOutcome{Code: returnDenied}))
	require.NoError(t, f.setCredentialResult(ctx, "A", "s", outcome))

	again, ok := f.credentialState(ctx, "A", "s")
	require.True(t, ok)
	require.True(t, again.Used)
	require.Equal(t, &outcome, again.Page.Outcome)
	require.Equal(t, syntax.DID("did:plc:abc"), again.Page.Person)
}

package connections

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

// A record from before records named a member says nobody to connect for, so a
// connection started before that deploy counts as expired.
func TestFlowWithoutMemberIsExpired(t *testing.T) {
	kv := keyval_testutil.New(t)
	s := New(nil, nil, nil, nil, nil, kv, "")
	require.NoError(t, kv.Namespace("oauth_flows").Put(t.Context(), "cred:state-1",
		json.RawMessage(`{"b":"browser-1","v":{"r":"req-1","p":"openai.com","t":"/ui/x"}}`),
		flowTTL))

	for range 2 {
		_, ok := s.credentialState(t.Context(), "browser-1", "state-1")
		require.False(t, ok)
	}
}

func TestSetOutcome(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, keyval_testutil.New(t), "")
	ctx := t.Context()
	want := outcome{Org: testGroup, Connection: "c1", Provider: "slack.com"}
	require.NoError(t, s.setOutcome(ctx, "A", "s", want))

	for range 2 {
		got, ok := s.ended(ctx, "A", "s")
		require.True(t, ok)
		require.Equal(t, want, got)
	}
	_, ok := s.ended(ctx, "B", "s")
	require.False(t, ok, "another browser's")
	_, ok = s.ended(ctx, "A", "other")
	require.False(t, ok)
}

// A second hit of the callback writes the flow back, which must not undo the
// outcome the first one kept meanwhile.
func TestOutcomeSurvivesASecondHit(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, keyval_testutil.New(t), "")
	ctx := t.Context()
	require.NoError(t, s.saveCredentialState(
		ctx, "A", "s", credentialFlow{Org: testGroup, Member: didA},
	))
	require.NoError(t, s.setOutcome(
		ctx, "A", "s", outcome{Org: testGroup, Code: returnDenied},
	))
	_, ok := s.credentialState(ctx, "A", "s")
	require.True(t, ok)

	got, ok := s.ended(ctx, "A", "s")
	require.True(t, ok)
	require.Equal(t, returnDenied, got.Code)
}

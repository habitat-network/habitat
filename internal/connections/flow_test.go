package connections

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

// A connection started before a deploy may finish after it.
func TestFlowReadsTodaysRecord(t *testing.T) {
	kv := keyval_testutil.New(t)
	s := New(nil, nil, nil, nil, kv, "")
	require.NoError(t, kv.Namespace("oauth_flows").Put(t.Context(), "cred:state-1",
		json.RawMessage(`{"b":"browser-1","v":{"r":"req-1","p":"openai.com"}}`), flowTTL))

	got, ok := s.credentialState(t.Context(), "browser-1", "state-1")
	require.True(t, ok)
	require.Equal(t, credentialFlow{RequestKey: "req-1", Provider: "openai.com"}, got)
	require.Equal(t, "/ui/login/consent?request=req-1", got.returnPath())

	got, ok = s.credentialState(t.Context(), "browser-1", "state-1")
	require.True(t, ok)
	require.Equal(
		t, credentialFlow{RequestKey: "req-1", Provider: "openai.com", Used: true}, got,
	)
}

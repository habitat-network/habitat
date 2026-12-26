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
	s := New(nil, nil, nil, nil, kv, "")
	require.NoError(t, kv.Namespace("oauth_flows").Put(t.Context(), "cred:state-1",
		json.RawMessage(`{"b":"browser-1","v":{"r":"req-1","p":"openai.com","t":"/ui/x"}}`),
		flowTTL))

	for range 2 {
		_, ok := s.credentialState(t.Context(), "browser-1", "state-1")
		require.False(t, ok)
	}
}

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

func TestSetCredentialResult(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, keyval_testutil.New(t), "")
	ctx := t.Context()
	flow := credentialFlow{
		Org: testGroup, Member: didA, Provider: "slack.com", Page: &pageFlow{Owner: ownerOrg},
	}
	require.Error(t, s.saveCredentialState(ctx, "A", "", flow))
	require.NoError(t, s.saveCredentialState(ctx, "A", "s", flow))
	first, ok := s.credentialState(ctx, "A", "s")
	require.True(t, ok)
	require.Equal(t, flow, first)

	outcome := pageOutcome{Connection: "c1", Provider: "slack.com"}
	require.Error(t, s.setCredentialResult(ctx, "A", "other", outcome))
	require.Error(t, s.setCredentialResult(ctx, "B", "s", pageOutcome{Code: returnDenied}))
	require.NoError(t, s.setCredentialResult(ctx, "A", "s", outcome))

	again, ok := s.credentialState(ctx, "A", "s")
	require.True(t, ok)
	require.True(t, again.Used)
	require.Equal(t, &outcome, again.Page.Outcome)
	require.Equal(t, didA, again.Member)

	// A connection started during consent has no page to end.
	require.NoError(t, s.saveCredentialState(ctx, "A", "c", credentialFlow{Member: didA}))
	require.Error(t, s.setCredentialResult(ctx, "A", "c", outcome))
}

package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_ListMembersOnlyForTheAuthority pins 0016: "By default, a space's
// policy and member list are visible only to the authority, through getSpace
// and listMembers." Readers of a space that publishes its member list read the
// published com.atproto.memberspace.member records instead.
func TestServer_ListMembersOnlyForTheAuthority(t *testing.T) {
	caller := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, caller),
	)

	list := func(t *testing.T, as syntax.DID, policy spaces.Policy, skey habitat_syntax.SpaceKey) int {
		t.Helper()
		uri, err := ts.SpaceLifecycle.Create(t.Context(), owner, groupTp, "roster-"+skey, policy)
		require.NoError(t, err)
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, alice))
		caller.Caller = authn.Account{DID: as}
		req := httptest.NewRequest(http.MethodGet,
			"/xrpc/com.atproto.memberspace.listMembers?space="+url.QueryEscape(uri.String()),
			http.NoBody)
		w := httptest.NewRecorder()
		spacehandler.ListMembers(ts.Services, w, req)
		return w.Code
	}
	private := spaces.Policy{Type: spaces.PolicyMemberSpace}
	published := spaces.Policy{Type: spaces.PolicyMemberSpace, PublishMembers: true}

	require.Equal(t, http.StatusOK, list(t, owner, private, "authority"))
	require.NotEqual(t, http.StatusOK, list(t, alice, private, "member"),
		"a member can't list a private member list")
	require.NotEqual(t, http.StatusOK, list(t, alice, published, "published"),
		"a published member list is read as records, not through listMembers")
}

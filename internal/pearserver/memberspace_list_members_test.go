package pearserver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// callerMethod is an authn.Method that authenticates every request as did.
type callerMethod struct{ did syntax.DID }

func (c *callerMethod) CanHandle(*http.Request) bool { return true }

func (c *callerMethod) Validate(
	http.ResponseWriter, *http.Request, ...string,
) (*authn.CredentialInfo, bool) {
	return &authn.CredentialInfo{Subject: c.did}, true
}

// enforcerAuthorizer authorizes through the test server's enforcer, which
// exists only once the server, and so its validator, has been built.
type enforcerAuthorizer struct{ enforcer *spacepolicy.Enforcer }

func (a *enforcerAuthorizer) Authorize(
	ctx context.Context, req spacepolicy.Request,
) (spacepolicy.Decision, error) {
	return a.enforcer.Authorize(ctx, req)
}

// TestServer_ListMembersOnlyForTheAuthority pins 0016: "By default, a space's
// policy and member list are visible only to the authority, through getSpace
// and listMembers." Readers of a space that publishes its member list read the
// published com.atproto.memberspace.member records instead.
func TestServer_ListMembersOnlyForTheAuthority(t *testing.T) {
	caller := &callerMethod{}
	authorizer := &enforcerAuthorizer{}
	ts := pearserver_testutil.NewTestServer(t, pearserver_testutil.WithValidator(
		authn.NewValidator(caller, nil /* serviceAuth */, nil, nil, authorizer),
	))
	authorizer.enforcer = ts.Enforcer

	list := func(t *testing.T, as syntax.DID, policy spaces.Policy, skey habitat_syntax.SpaceKey) int {
		t.Helper()
		uri, err := ts.SpaceLifecycle.Create(t.Context(), owner, groupTp, "roster-"+skey, policy)
		require.NoError(t, err)
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, alice))
		caller.did = as
		req := httptest.NewRequest(http.MethodGet,
			"/xrpc/com.atproto.memberspace.listMembers?space="+url.QueryEscape(uri.String()),
			http.NoBody)
		w := httptest.NewRecorder()
		ts.Server.ListMembers(w, req)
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

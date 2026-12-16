package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	mcphandler "github.com/habitat-network/habitat/internal/pear/handlers/mcp"
	searchhandler "github.com/habitat-network/habitat/internal/pear/handlers/search"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

// serverFor returns a TestServer over ts's stores that authenticates every
// request presenting method's credential as caller, and offers no other
// method.
func serverFor(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	method authn.ValidatorMethod,
	caller authn.Caller,
) *handlers_testutil.TestServer {
	t.Helper()
	return handlers_testutil.NewTestServer(t,
		handlers_testutil.WithDB(ts.DB),
		handlers_testutil.WithFGA(ts.FGA),
		handlers_testutil.WithSpaceStore(ts.SpaceStore),
		handlers_testutil.WithVerifier(method, &authntest.Verifier{Caller: caller}),
	)
}

// groupHostCalls are one call to each kind of method a group's host serves
// its members: one any member may make, and one their roles must grant.
func groupHostCalls(
	client *httpx_testutil.TestXRPCClient, ts *handlers_testutil.TestServer, org string,
) map[string]int {
	var listed habitat.NetworkHabitatMcpListServersOutput
	var collections habitat.NetworkHabitatSearchListCollectionsOutput
	return map[string]int{
		"mcp.listServers": client.Query(
			ts.Handler(mcphandler.ListServers), url.Values{"org": {org}}, &listed,
		),
		"search.listCollections": client.Query(
			ts.Handler(searchhandler.ListCollections), url.Values{"org": {org}}, &collections,
		),
	}
}

// A group's host serves its members through their own PDS, which signs each
// call as the member. The member's OAuth session itself is not taken.
func TestServer_GroupHostMethodsTakeOnlyServiceAuth(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	for name, code := range groupHostCalls(client, ts, org) {
		require.Equal(t, http.StatusOK, code, name)
	}
	session := serverFor(t, ts, authn.ValidatorMethodOAuth, authn.Account{DID: admin})
	for name, code := range groupHostCalls(client, session, org) {
		require.Equal(t, http.StatusUnauthorized, code, name)
	}
}

// A call a PDS signed as the group, for a group's session, is not a member's
// call: the group is not one of its own members and holds no role.
func TestServer_GroupHostMethodsRefuseTheGroupItself(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	asGroup := serverFor(
		t, ts, authn.ValidatorMethodServiceAuth, authn.Service{DID: syntax.DID(org)},
	)
	for name, code := range groupHostCalls(client, asGroup, org) {
		require.Equal(t, http.StatusUnauthorized, code, name)
	}
}

// The LLM gateway is used by a member in their own name, with their own
// session as the API key. A group's session is refused even when the member
// who authorized it could use the gateway themselves.
func TestServerLlmOpenAICompatibleAPIRefusesAGroupSession(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	models := func(ts *handlers_testutil.TestServer) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/llm/"+org+"/v1/models", http.NoBody)
		w := httptest.NewRecorder()
		ts.Server.ServeHTTP(w, req)
		return w
	}

	member := serverFor(t, ts, authn.ValidatorMethodOAuth, authn.Account{DID: admin})
	require.Equal(t, http.StatusOK, models(member).Code)

	session := serverFor(t, ts, authn.ValidatorMethodOAuth, authn.GroupSession{
		Group: syntax.DID(org), Authorizer: admin,
	})
	w := models(session)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), `"code":"not_a_member"`)
}

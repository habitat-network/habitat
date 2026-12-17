package credential_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	credhandler "github.com/habitat-network/habitat/internal/pear/handlers/credential"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

var (
	alice = handlers_testutil.Alice
	admin = handlers_testutil.Admin
)

func put(
	t *testing.T, ts *handlers_testutil.TestServer, org, role string, permissions ...string,
) int {
	t.Helper()
	var none struct{}
	return httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Handler(credhandler.PutRolePolicy),
		habitat.NetworkHabitatCredentialPutRolePolicyInput{
			Org: org, Role: role, Permissions: permissions,
		},
		&none,
	)
}

func list(
	t *testing.T, ts *handlers_testutil.TestServer, org string,
) (habitat.NetworkHabitatCredentialListRolePoliciesOutput, int) {
	t.Helper()
	var out habitat.NetworkHabitatCredentialListRolePoliciesOutput
	status := httpx_testutil.NewTestXRPCClient(t).Query(
		ts.Handler(credhandler.ListRolePolicies),
		url.Values{"org": {org}},
		&out,
	)
	return out, status
}

func TestRolePolicyPutThenList(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	require.Equal(t, http.StatusOK, put(t, ts, org, "member", "credential:openai.com?action=proxy"))

	out, status := list(t, ts, org)
	require.Equal(t, http.StatusOK, status)
	byRole := map[string][]string{}
	var roles []string
	for _, p := range out.Policies {
		byRole[p.Role] = p.Permissions
		roles = append(roles, p.Role)
	}
	require.Equal(t, []string{"credential:openai.com?action=proxy"}, byRole["member"])
	require.Contains(t, byRole, "admin", "the admin role's default policy is listed")
	require.IsIncreasing(t, roles, "sorted by role")
}

func TestRolePolicyPutRejectsUnknownProvider(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	require.Equal(t, http.StatusBadRequest, put(t, ts, org, "member", "credential:nosuch.example"))
	require.Equal(t, http.StatusBadRequest, put(t, ts, org, "member", "credential:mcp"))
	require.Equal(t, http.StatusOK, put(t, ts, org, "member", "credential:*"))
	require.Equal(t, http.StatusOK, put(t, ts, org, "member", "credential:openai.com"))
}

func TestRolePolicyPutRejectsNonCredentialScope(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	require.Equal(t, http.StatusBadRequest, put(
		t, ts, org, "member", "rpc:network.habitat.llm.addConnection?aud=*",
	))
	require.Equal(t, http.StatusBadRequest, put(t, ts, org, "member", "not a scope"))
	require.Equal(t, http.StatusBadRequest, put(t, ts, org, "member", string(make([]byte, 2001))))
}

func TestRolePolicyPutUnknownRole(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	require.Equal(t, http.StatusNotFound, put(t, ts, org, "nosuchrole", "credential:*"))
}

func TestRolePolicyDelete(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	require.Equal(t, http.StatusOK, put(t, ts, org, "member", "credential:*"))

	var none struct{}
	del := func() int {
		return httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(credhandler.DeleteRolePolicy),
			habitat.NetworkHabitatCredentialDeleteRolePolicyInput{Org: org, Role: "member"},
			&none,
		)
	}
	require.Equal(t, http.StatusOK, del())
	require.Equal(t, http.StatusOK, del(), "deleting nothing is not an error")

	out, status := list(t, ts, org)
	require.Equal(t, http.StatusOK, status)
	for _, p := range out.Policies {
		require.NotEqual(t, "member", p.Role)
	}
}

func TestRolePolicyBadRequests(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	for name, handler := range map[string]http.HandlerFunc{
		"put":    ts.Handler(credhandler.PutRolePolicy),
		"delete": ts.Handler(credhandler.DeleteRolePolicy),
	} {
		for body, want := range map[string]int{
			"{":                              http.StatusBadRequest,
			`{"org":"` + org + `"}`:          http.StatusBadRequest,
			`{"org":"nope","role":"member"}`: http.StatusBadRequest,
		} {
			rec := httptest.NewRecorder()
			handler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
			require.Equal(t, want, rec.Code, "%s %s", name, body)
		}
	}

	rec := httptest.NewRecorder()
	ts.Handler(credhandler.ListRolePolicies)(
		rec, httptest.NewRequest(http.MethodGet, "/?org=nope", http.NoBody),
	)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestRolePolicyRequiresConfigurePermission(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, alice)
	org := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	handlers_testutil.AdmitToGroup(t, ts, org, alice)

	require.Equal(t, http.StatusUnauthorized, put(t, ts, org, "member", "credential:*"))

	var none struct{}
	require.Equal(t, http.StatusUnauthorized, httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Handler(credhandler.DeleteRolePolicy),
		habitat.NetworkHabitatCredentialDeleteRolePolicyInput{Org: org, Role: "member"},
		&none,
	))
	_, status := list(t, ts, org)
	require.Equal(t, http.StatusUnauthorized, status)
}

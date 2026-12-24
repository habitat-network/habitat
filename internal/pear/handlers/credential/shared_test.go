package credential_test

import (
	"net/http"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/credentials"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	credhandler "github.com/habitat-network/habitat/internal/pear/handlers/credential"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

// connectChat connects a fakechat account, <member>@chat, for member, shared
// or not.
func connectChat(
	t *testing.T, ts *handlers_testutil.TestServer, org string, member syntax.DID, key string,
	shared bool,
) credentials.Connection {
	t.Helper()
	conn, err := ts.Services.Credentials.ConnectWithForm(t.Context(), credentials.ConnectInput{
		Org: syntax.DID(org), Member: member, Provider: fakechat, Name: "chat " + key,
		Actor: member, Shared: shared,
	}, map[string]string{"host": host, "apiKey": key})
	require.NoError(t, err)
	// Only a provider may report an account, and fakechat reports none.
	conn.Account = string(member) + "@chat"
	require.NoError(t, ts.Services.DB.Table("credential_connections").
		Where("id = ?", string(conn.ID)).Update("account", conn.Account).Error)
	return conn
}

func setShared(
	t *testing.T, ts *handlers_testutil.TestServer, org string, id credentials.ConnectionID,
	shared bool,
) (int, string) {
	t.Helper()
	var out struct{ Error string }
	status := httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Handler(credhandler.SetShared),
		habitat.NetworkHabitatCredentialSetSharedInput{Org: org, Id: string(id), Shared: shared},
		&out,
	)
	return status, out.Error
}

func TestSetSharedOwnConnection(t *testing.T) {
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	org := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	handlers_testutil.AdmitToGroup(t, adminTS, org, alice)
	conn := connectChat(t, aliceTS, org, alice, "k", false)

	status, _ := setShared(t, aliceTS, org, conn.ID, true)
	require.Equal(t, http.StatusOK, status)
	got, err := aliceTS.Services.Credentials.GetConnection(t.Context(), syntax.DID(org), conn.ID)
	require.NoError(t, err)
	require.True(t, got.Shared)

	var out habitat.NetworkHabitatCredentialListConnectionsOutput
	require.Equal(t, http.StatusOK, httpx_testutil.NewTestXRPCClient(t).Query(
		aliceTS.Handler(credhandler.ListConnections), orgQuery(org), &out))
	require.Len(t, out.Connections, 1)
	require.True(t, out.Connections[0].Shared)
	require.Equal(t, string(alice)+"@chat", out.Connections[0].Account)

	status, _ = setShared(t, aliceTS, org, conn.ID, false)
	require.Equal(t, http.StatusOK, status)
	got, err = aliceTS.Services.Credentials.GetConnection(t.Context(), syntax.DID(org), conn.ID)
	require.NoError(t, err)
	require.False(t, got.Shared)
}

func TestSetSharedRefusesOthersAndUnshareable(t *testing.T) {
	adminTS, aliceTS := handlers_testutil.NewSharedTestServers(t)
	org := handlers_testutil.NewTestGroup(t, adminTS, "acme", admin)
	handlers_testutil.AdmitToGroup(t, adminTS, org, alice)
	conn := connectChat(t, aliceTS, org, alice, "k", false)

	// Not even the admin can share, or learn of, a member's connection.
	status, code := setShared(t, adminTS, org, conn.ID, true)
	require.Equal(t, http.StatusNotFound, status)
	require.Equal(t, "ConnectionNotFound", code)
	// An org connection is no member's to share.
	orgConn := connectGitHub(t, adminTS, org, "", "Org GitHub", "")
	status, _ = setShared(t, adminTS, org, orgConn.ID, true)
	require.Equal(t, http.StatusNotFound, status)
	status, _ = setShared(t, aliceTS, org, "no-such-id", true)
	require.Equal(t, http.StatusNotFound, status)

	// GitHub's connections cannot be shared.
	gh := connectGitHub(t, aliceTS, org, alice, "Mine", "")
	status, code = setShared(t, aliceTS, org, gh.ID, true)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "NotShareable", code)

	got, err := aliceTS.Services.Credentials.GetConnection(t.Context(), syntax.DID(org), conn.ID)
	require.NoError(t, err)
	require.False(t, got.Shared)
}

func TestCredentialAppUsesASharedMemberConnection(t *testing.T) {
	e := setup(t)
	shared := connectChat(t, e.ts, e.org, bob, "bob-key", true)
	connectChat(t, e.ts, e.org, admin, "admin-key", false)

	listed := e.list(t)
	require.Len(t, listed, 2)
	byID := map[string]habitat.NetworkHabitatCredentialDefsConnection{}
	for _, c := range listed {
		byID[c.Id] = c
	}
	require.Empty(t, byID[e.conn].Member)
	b, ok := byID[string(shared.ID)]
	require.True(t, ok)
	require.Equal(t, string(bob), b.Member)
	require.Equal(t, string(bob)+"@chat", b.Account)
	require.Equal(t, fakechat, b.Provider)
	require.Equal(t, []string{"proxy"}, b.Actions)

	orgConn := e.conn
	e.conn = string(shared.ID)
	status, _, _ := e.proxy(t)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "Bearer bob-key", e.src.lastAuth)
	// Verify needs the token's secret: never for a shared connection.
	status, _ = e.verify(t, "{}")
	require.Equal(t, http.StatusBadRequest, status)

	// A session whose scopes or roles do not allow the provider sees none.
	e.as(admin, app, "credential:slack.com?action=proxy")
	require.Empty(t, e.list(t))
	e.as(admin, app, useScope)

	// Unshared, it is gone at once.
	require.NoError(t, e.ts.Services.Credentials.SetShared(
		t.Context(), syntax.DID(e.org), bob, shared.ID, false))
	e.src.lastAuth = ""
	status, _, code := e.proxy(t)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "ConnectionUnavailable", code)
	require.Empty(t, e.src.lastAuth)
	listed = e.list(t)
	require.Len(t, listed, 1)
	require.Equal(t, orgConn, listed[0].Id)
}

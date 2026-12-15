package pearserver_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	"github.com/habitat-network/habitat/internal/utils"
)

// confirmingEndpoint serves confirmRegistration, echoing the challenge unless
// echo says otherwise.
func confirmingEndpoint(t *testing.T, echo func(string) string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/xrpc/com.atproto.space.confirmRegistration", r.URL.Path)
		var in struct{ Space, Token, Challenge string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		require.NoError(t, json.NewEncoder(w).Encode(map[string]string{
			"challenge": echo(in.Challenge),
		}))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestServerAuthorizeSpaceSyncIssuesCredentialAndRegistersWebhook(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		owner,
		groupTp,
		"sync",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	endpoint := confirmingEndpoint(t, func(c string) string { return c })

	var out comatproto.ComAtprotoSpaceAuthorizeSpaceSyncOutput
	code := httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Server.AuthorizeSpaceSync,
		comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
			Space:           uri.String(),
			CredentialKey:   credentialKid(t),
			DelegationToken: delegationToken(t, ts, owner, uri),
			Notify: &comatproto.ComAtprotoSpaceAuthorizeSpaceSyncNotify{
				Endpoint: endpoint.URL + "/", Token: "tok",
			},
		},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	require.NotEmpty(t, out.Credential)
	rev, err := ts.SpaceStore.SpaceRev(t.Context(), uri)
	require.NoError(t, err)
	require.Equal(t, rev.String(), out.SpaceRev)

	hooks, err := ts.NotifyStore.ListWebhooks(t.Context(), uri)
	require.NoError(t, err)
	require.Len(t, hooks, 1)
	require.Equal(t, endpoint.URL, hooks[0].Endpoint)
	require.Equal(t, "tok", hooks[0].Token)
}

func TestServerAuthorizeSpaceSyncRejectsUnconfirmedRegistration(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		owner,
		groupTp,
		"unconfirmed",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	endpoint := confirmingEndpoint(t, func(string) string { return "wrong" })

	var apiErr atclient.ErrorBody
	code := httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Server.AuthorizeSpaceSync,
		comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
			Space:           uri.String(),
			CredentialKey:   credentialKid(t),
			DelegationToken: delegationToken(t, ts, owner, uri),
			Notify: &comatproto.ComAtprotoSpaceAuthorizeSpaceSyncNotify{
				Endpoint: endpoint.URL, Token: "tok",
			},
		},
		&apiErr,
	)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "RegistrationNotConfirmed", apiErr.Name)
	hooks, err := ts.NotifyStore.ListWebhooks(t.Context(), uri)
	require.NoError(t, err)
	require.Empty(t, hooks)
}

func TestServerAuthorizeSpaceSyncWithoutNotifyOnlyIssuesCredential(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		owner,
		groupTp,
		"plain",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	var out comatproto.ComAtprotoSpaceAuthorizeSpaceSyncOutput
	code := httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Server.AuthorizeSpaceSync,
		comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
			Space:           uri.String(),
			CredentialKey:   credentialKid(t),
			DelegationToken: delegationToken(t, ts, owner, uri),
		},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	require.NotEmpty(t, out.Credential)
}

func TestServerAuthorizeSpaceSyncRejectsBadNotify(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		owner,
		groupTp,
		"badnotify",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	for name, n := range map[string]comatproto.ComAtprotoSpaceAuthorizeSpaceSyncNotify{
		"empty token":    {Endpoint: "https://syncer.example", Token: ""},
		"long token":     {Endpoint: "https://syncer.example", Token: string(make([]byte, 513))},
		"not a url":      {Endpoint: "syncer", Token: "t"},
		"embedded creds": {Endpoint: "https://u:p@syncer.example", Token: "t"},
	} {
		t.Run(name, func(t *testing.T) {
			var apiErr atclient.ErrorBody
			code := httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Server.AuthorizeSpaceSync,
				comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
					Space:           uri.String(),
					CredentialKey:   credentialKid(t),
					DelegationToken: delegationToken(t, ts, owner, uri),
					Notify:          &n,
				},
				&apiErr,
			)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "InvalidRequest", apiErr.Name)
		})
	}
}

// A bridged space's credential lives utils.BridgeSpaceCredentialTTL, and its
// webhook registration ends when the credential does.
func TestServerAuthorizeSpaceSyncBridgedSpaceEndsWithinBridgeTTL(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(), owner, "network.habitat.bridge.fake.room", "room",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	endpoint := confirmingEndpoint(t, func(c string) string { return c })

	before := time.Now()
	var out comatproto.ComAtprotoSpaceAuthorizeSpaceSyncOutput
	code := httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Server.AuthorizeSpaceSync,
		comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
			Space:           uri.String(),
			CredentialKey:   credentialKid(t),
			DelegationToken: delegationToken(t, ts, owner, uri),
			Notify: &comatproto.ComAtprotoSpaceAuthorizeSpaceSyncNotify{
				Endpoint: endpoint.URL + "/", Token: "tok",
			},
		},
		&out,
	)
	require.Equal(t, http.StatusOK, code)

	claims := jwt.MapClaims{}
	_, _, err = jwt.NewParser().ParseUnverified(out.Credential, claims)
	require.NoError(t, err)
	iat, err := claims.GetIssuedAt()
	require.NoError(t, err)
	exp, err := claims.GetExpirationTime()
	require.NoError(t, err)
	require.Equal(t, utils.BridgeSpaceCredentialTTL, exp.Sub(iat.Time))

	hooks, err := ts.NotifyStore.ListWebhooks(t.Context(), uri)
	require.NoError(t, err)
	require.Len(t, hooks, 1)
	require.WithinRange(t, hooks[0].ExpiresAt,
		before, time.Now().Add(utils.BridgeSpaceCredentialTTL))
	// The registration cannot outlive the credential it came with.
	require.WithinDuration(t, exp.Time, hooks[0].ExpiresAt, time.Millisecond)
	require.False(t, hooks[0].ExpiresAt.After(exp.Time))
}

// Renewing a credential runs the enforcer and the bridge gate again: owner,
// a member of the bridged space but not its authority, gets a credential, and
// once the gate blocks them (the source revoked them, they left the group)
// no new one.
func TestServerAuthorizeSpaceSyncRenewalRechecksBridgeGate(t *testing.T) {
	r := newGatedRelations(t)
	renew := func(out any) int {
		return httpx_testutil.NewTestXRPCClient(t).Procedure(
			r.ts.Server.AuthorizeSpaceSync,
			comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
				Space:           r.bridged.String(),
				CredentialKey:   credentialKid(t),
				DelegationToken: delegationToken(t, r.ts, owner, r.bridged),
			},
			out,
		)
	}
	var out comatproto.ComAtprotoSpaceAuthorizeSpaceSyncOutput
	require.Equal(t, http.StatusOK, renew(&out))
	require.NotEmpty(t, out.Credential)

	r.leave(owner)
	var apiErr atclient.ErrorBody
	require.Equal(t, http.StatusBadRequest, renew(&apiErr))
	require.Equal(t, "AccountNotAuthorized", apiErr.Name)
}

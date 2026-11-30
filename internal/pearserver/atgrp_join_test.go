package pearserver_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
)

// TestServer_GroupMembership has a user join and leave groups over service
// auth.
func TestServer_GroupMembership(t *testing.T) {
	cred := &authn.CredentialInfo{Subject: alice, Method: authn.ValidatorMethodServiceAuth}
	ts := pearserver_testutil.NewTestServer(
		t, pearserver_testutil.WithValidator(authntest.NewSuccessValidator(cred)),
	)
	provisioner := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive)
	create := func(handle string, policy atgrp.JoinPolicy) syntax.DID {
		group, err := provisioner.CreateGroup(t.Context(), atgrp.CreateGroupInput{
			Handle:     handle,
			Creator:    owner,
			About:      atgrp_api.OrgAtgrpAbout{DisplayName: handle},
			JoinPolicy: policy,
		})
		require.NoError(t, err)
		return group
	}
	open := create("openclub", atgrp.JoinPolicyOpen)
	closed := create("closedclub", atgrp.JoinPolicyInvite)

	call := func(h http.HandlerFunc, nsid string, in any) (int, string) {
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/xrpc/"+nsid, bytes.NewReader(body)))
		return w.Code, w.Body.String()
	}
	join := func(group syntax.DID, invite string) (int, string) {
		return call(ts.Server.AtgrpRequestJoin, "org.atgrp.requestJoin",
			atgrp_api.OrgAtgrpRequestJoinInput{Group: group.String(), Invite: invite})
	}
	leave := func(group syntax.DID) (int, string) {
		return call(ts.Server.AtgrpLeaveGroup, "org.atgrp.leaveGroup",
			atgrp_api.OrgAtgrpLeaveGroupInput{Group: group.String()})
	}

	code, body := join(open, "")
	require.Equal(t, http.StatusOK, code, body)
	var out atgrp_api.OrgAtgrpRequestJoinOutput
	require.NoError(t, json.Unmarshal([]byte(body), &out))
	require.Equal(t, "admitted", out.Status)
	require.NotNil(t, out.Membership)
	member, err := atgrp.NewStore(ts.DB, ts.SpaceStore).GetMembership(t.Context(), open, alice)
	require.NoError(t, err)
	require.Equal(t, member.Ref.Uri, out.Membership.Uri)
	require.Equal(t, member.Ref.Cid, out.Membership.Cid)

	code, body = join(closed, "")
	require.Equal(t, http.StatusForbidden, code, body)
	require.Contains(t, body, "JoinClosed")
	code, body = join(closed, "not an invite")
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "InvalidInvite")
	code, body = join("did:plc:nobody", "")
	require.Equal(t, http.StatusNotFound, code, body)
	require.Contains(t, body, "GroupNotFound")

	code, body = leave(open)
	require.Equal(t, http.StatusOK, code, body)
	_, err = atgrp.NewStore(ts.DB, ts.SpaceStore).GetMembership(t.Context(), open, alice)
	require.Error(t, err)

	cred.Subject = owner
	code, body = leave(open)
	require.Equal(t, http.StatusBadRequest, code, body)
	code, body = leave("did:plc:nobody")
	require.Equal(t, http.StatusNotFound, code, body)
}

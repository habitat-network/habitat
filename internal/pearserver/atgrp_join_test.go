package pearserver_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/opt"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_GroupMembership has a user join a group on an invite and leave it,
// over service auth.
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
			About:      atgrp_api.About{DisplayName: handle},
			JoinPolicy: policy,
		})
		require.NoError(t, err)
		return group
	}
	club := create("club", atgrp.JoinPolicyInvite)
	other := create("otherclub", atgrp.JoinPolicyOpen)

	call := func(h http.HandlerFunc, nsid string, in any) (int, string) {
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/xrpc/"+nsid, bytes.NewReader(body)))
		return w.Code, w.Body.String()
	}
	join := func(group syntax.DID, invite string) (int, string) {
		return call(ts.Server.AtgrpRequestJoin, "org.atgrp.requestJoin",
			atgrp_api.RequestJoin_Input{Group: group.String(), Invite: opt.String(invite)})
	}
	leave := func(group syntax.DID) (int, string) {
		return call(ts.Server.AtgrpLeaveGroup, "org.atgrp.leaveGroup",
			atgrp_api.LeaveGroup_Input{Group: group.String()})
	}

	// An invite from the group, in alice's inbox.
	inbox := atgrp.InboxSpace(alice)
	_, err := ts.SpaceStore.CreateSpace(t.Context(), alice, atgrp.InboxSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublicWrite: true})
	require.NoError(t, err)
	value, err := spaces.MarshalRecord(
		atgrp_api.Invite{CreatedAt: time.Now().UTC().Format(time.RFC3339)},
	)
	require.NoError(t, err)
	inviteURI, _, err := ts.SpaceStore.PutRecord(
		t.Context(), inbox, club, atgrp.InviteCollection, "3jzfcijpj2z2a", value,
	)
	require.NoError(t, err)

	code, body := join(club, "")
	require.Equal(t, http.StatusForbidden, code, body)
	require.Contains(t, body, "JoinClosed")
	code, body = join(other, "")
	require.Equal(t, http.StatusForbidden, code, body, "even an open group admits by invite")
	code, body = join(club, "not an invite")
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "InvalidInvite")
	nobodysInvite := habitat_syntax.ConstructSpaceRecordURI(
		inbox, "did:plc:nobody", atgrp.InviteCollection, "3jzfcijpj2z2a",
	)
	code, body = join("did:plc:nobody", nobodysInvite.AtSpace().String())
	require.Equal(t, http.StatusNotFound, code, body)
	require.Contains(t, body, "GroupNotFound")

	code, body = join(club, inviteURI.AtSpace().String())
	require.Equal(t, http.StatusOK, code, body)
	var out atgrp_api.RequestJoin_Output
	require.NoError(t, json.Unmarshal([]byte(body), &out))
	require.Equal(t, "admitted", out.Status)
	require.NotNil(t, out.Membership)
	groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
	member, err := groups.GetMembership(t.Context(), club, alice)
	require.NoError(t, err)
	require.Equal(t, member.Ref.Uri, out.Membership.Uri)
	require.Equal(t, member.Ref.Cid, out.Membership.Cid)

	code, body = leave(club)
	require.Equal(t, http.StatusOK, code, body)
	_, err = groups.GetMembership(t.Context(), club, alice)
	require.Error(t, err)

	cred.Subject = owner
	code, body = leave(club)
	require.Equal(t, http.StatusBadRequest, code, body)
	code, body = leave("did:plc:nobody")
	require.Equal(t, http.StatusNotFound, code, body)
}

package handlers_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	atgrphandler "github.com/habitat-network/habitat/internal/pear/handlers/atgrp"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_GroupMembership has a user join a group on an invite and leave it,
// over service auth.
func TestServer_GroupMembership(t *testing.T) {
	caller := &authntest.Verifier{Caller: authn.Service{DID: alice}}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodServiceAuth, caller),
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
		return call(ts.Handler(atgrphandler.RequestJoin), "org.atgrp.requestJoin",
			atgrp_api.OrgAtgrpRequestJoinInput{Group: group.String(), Invite: invite})
	}
	leave := func(group syntax.DID) (int, string) {
		return call(ts.Handler(atgrphandler.LeaveGroup), "org.atgrp.leaveGroup",
			atgrp_api.OrgAtgrpLeaveGroupInput{Group: group.String()})
	}

	// An invite from the group, in alice's inbox.
	inbox := atgrp.InboxSpace(alice)
	_, err := ts.SpaceStore.CreateSpace(t.Context(), alice, atgrp.InboxSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublicWrite: true})
	require.NoError(t, err)
	value, err := spaces.MarshalRecord(
		atgrp_api.OrgAtgrpInvite{CreatedAt: time.Now().UTC().Format(time.RFC3339)},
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
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "GroupNotFound")

	code, body = join(club, inviteURI.AtSpace().String())
	require.Equal(t, http.StatusOK, code, body)
	var out atgrp_api.OrgAtgrpRequestJoinOutput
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

	caller.Caller = authn.Service{DID: owner}
	code, body = leave(club)
	require.Equal(t, http.StatusBadRequest, code, body)
	code, body = leave("did:plc:nobody")
	require.Equal(t, http.StatusBadRequest, code, body)
}

// TestServer_GroupMembershipTakesOnlyServiceAuth: joining and leaving are
// called through the member's PDS, so an OAuth session presented here
// directly is not taken.
func TestServer_GroupMembershipTakesOnlyServiceAuth(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t, handlers_testutil.WithVerifier(
		authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: alice}},
	))
	for nsid, handler := range map[string]http.HandlerFunc{
		"org.atgrp.requestJoin": ts.Handler(atgrphandler.RequestJoin),
		"org.atgrp.leaveGroup":  ts.Handler(atgrphandler.LeaveGroup),
	} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(
			http.MethodPost, "/xrpc/"+nsid, bytes.NewReader([]byte(`{"group":"did:plc:club"}`)),
		))
		require.Equal(t, http.StatusUnauthorized, w.Code, nsid)
	}
}

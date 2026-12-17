package space_test

import (
	"net/http"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
)

func TestServer_PutAndRemoveMembers(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	client := httpx_testutil.NewTestXRPCClient(t)
	uri, err := ts.SpaceLifecycle.Create(
		t.Context(),
		owner,
		groupTp,
		"batch",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	isMember := func(did string) bool {
		t.Helper()
		ok, err := ts.MemberManager.IsMember(t.Context(), org, uri, syntax.DID(did))
		require.NoError(t, err)
		return ok
	}

	var none struct{}
	code := client.Procedure(
		ts.Handler(spacehandler.PutMembers),
		comatproto.ComAtprotoMemberspacePutMembersInput{
			Space: uri.String(),
			Members: []comatproto.ComAtprotoMemberspaceDefsMember{
				{Did: "did:plc:alice", Read: true, Write: true},
				{Did: "did:plc:bob", Read: true, Write: true},
			},
		},
		&none,
	)
	require.Equal(t, http.StatusOK, code)
	require.True(t, isMember("did:plc:alice"))
	require.True(t, isMember("did:plc:bob"))

	// A member can be read-only, but write needs read.
	code = client.Procedure(
		ts.Handler(spacehandler.PutMembers),
		comatproto.ComAtprotoMemberspacePutMembersInput{
			Space: uri.String(),
			Members: []comatproto.ComAtprotoMemberspaceDefsMember{
				{Did: "did:plc:dave", Read: true, Write: false},
			},
		},
		&none,
	)
	require.Equal(t, http.StatusOK, code)
	require.True(t, isMember("did:plc:dave"))
	var apiErr atclient.ErrorBody
	code = client.Procedure(
		ts.Handler(spacehandler.PutMembers),
		comatproto.ComAtprotoMemberspacePutMembersInput{
			Space: uri.String(),
			Members: []comatproto.ComAtprotoMemberspaceDefsMember{
				{Did: "did:plc:carol", Read: false, Write: true},
			},
		},
		&apiErr,
	)
	require.Equal(t, http.StatusBadRequest, code)
	require.False(t, isMember("did:plc:carol"))

	// Non-members in the list are ignored.
	code = client.Procedure(
		ts.Handler(spacehandler.RemoveMembers),
		comatproto.ComAtprotoMemberspaceRemoveMembersInput{
			Space: uri.String(),
			Dids:  []string{"did:plc:alice", "did:plc:stranger"},
		},
		&none,
	)
	require.Equal(t, http.StatusOK, code)
	require.False(t, isMember("did:plc:alice"))
	require.True(t, isMember("did:plc:bob"))
}

func TestServer_PutMembersRequiresMemberspacePolicy(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	uri, err := ts.SpaceLifecycle.Create(
		t.Context(),
		owner,
		groupTp,
		"personal",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, ts.SpaceStore.SetSpacePolicy(
		t.Context(), uri, spaces.Policy{Type: spaces.PolicyPersonalSpace},
	))

	var apiErr atclient.ErrorBody
	code := httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Handler(spacehandler.PutMembers),
		comatproto.ComAtprotoMemberspacePutMembersInput{
			Space: uri.String(),
			Members: []comatproto.ComAtprotoMemberspaceDefsMember{
				{Did: "did:plc:alice", Read: true, Write: true},
			},
		},
		&apiErr,
	)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "PolicyMismatch", apiErr.Name)
}

func TestServer_RemoveMembersRefusedBatchRemovesNoOne(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	uri, err := ts.SpaceLifecycle.Create(
		t.Context(),
		owner,
		groupTp,
		"refused-removal",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, "did:plc:alice"))

	// The authority can't be removed, so the whole batch is refused, alice
	// included.
	var apiErr atclient.ErrorBody
	code := httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Handler(spacehandler.RemoveMembers),
		comatproto.ComAtprotoMemberspaceRemoveMembersInput{
			Space: uri.String(),
			Dids:  []string{"did:plc:alice", owner.String()},
		},
		&apiErr,
	)
	require.Equal(t, http.StatusBadRequest, code)
	entries, err := ts.MemberManager.ListMembers(t.Context(), uri)
	require.NoError(t, err)
	require.Len(t, entries, 1, "alice is still a member")
	require.Equal(t, syntax.DID("did:plc:alice"), entries[0].DID)
}

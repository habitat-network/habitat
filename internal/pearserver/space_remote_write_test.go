package pearserver_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/api/habitat"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestServer_WriteInviteToRemoteInbox(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	client := httpx_testutil.NewTestXRPCClient(t)
	inbox := habitat_syntax.ConstructSpaceURI("did:plc:invitee", "org.atgrp.inbox", "self")
	invite := map[string]any{
		"$type": "org.atgrp.invite", "createdAt": time.Now().UTC().Format(time.RFC3339),
	}
	create := func(space habitat_syntax.SpaceURI, collection string, rec map[string]any) (
		int, habitat.NetworkHabitatSpacePutRecordOutput,
	) {
		var out habitat.NetworkHabitatSpacePutRecordOutput
		code := client.Procedure(ts.Server.CreateRecord, habitat.NetworkHabitatSpacePutRecordInput{
			Space: space.String(), Repo: owner.String(), Collection: collection, Record: rec,
		}, &out)
		return code, out
	}

	t.Run("writes and revokes an invite, queuing a notification", func(t *testing.T) {
		code, out := create(inbox, "org.atgrp.invite", invite)
		require.Equal(t, http.StatusOK, code)

		uri, err := habitat_syntax.ParseSpaceRecordURI(out.Uri)
		require.NoError(t, err)
		_, err = ts.SpaceStore.GetRecord(t.Context(), inbox, owner, uri.Collection(), uri.Rkey())
		require.NoError(t, err)

		exists, err := ts.SpaceStore.CheckSpaceExists(t.Context(), inbox)
		require.NoError(t, err)
		require.False(t, exists, "the invitee hosts the inbox, not this server")

		due, err := ts.SpaceStore.ClaimRepoUpdates(t.Context(), time.Now().Add(time.Minute), 10)
		require.NoError(t, err)
		require.Len(t, due, 1)
		require.Equal(t, inbox, due[0].Space)
		require.Equal(t, owner, due[0].Repo)

		var del habitat.NetworkHabitatSpaceDeleteRecordOutput
		code = client.Procedure(
			ts.Server.DeleteRecord,
			habitat.NetworkHabitatSpaceDeleteRecordInput{
				Space: inbox.String(), Repo: owner.String(),
				Collection: "org.atgrp.invite", Rkey: uri.Rkey().String(),
			},
			&del,
		)
		require.Equal(t, http.StatusOK, code)
		_, err = ts.SpaceStore.GetRecord(t.Context(), inbox, owner, uri.Collection(), uri.Rkey())
		require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	})

	t.Run("clearRecords revokes every invite the caller wrote, queuing a notification", func(t *testing.T) {
		remote := habitat_syntax.ConstructSpaceURI("did:plc:clearee", "org.atgrp.inbox", "self")
		var out habitat.NetworkHabitatSpacePutRecordOutput
		require.Equal(t, http.StatusOK, client.Procedure(
			ts.Server.CreateRecord,
			habitat.NetworkHabitatSpacePutRecordInput{
				Space: remote.String(), Repo: owner.String(),
				Collection: "org.atgrp.invite", Record: invite,
			}, &out))
		_, err := ts.SpaceStore.ClaimRepoUpdates(t.Context(), time.Now().Add(time.Minute), 10)
		require.NoError(t, err)

		var cleared comatproto.ComAtprotoSpaceClearRecordsOutput
		require.Equal(t, http.StatusOK, client.Procedure(
			ts.Server.ClearRecords,
			comatproto.ComAtprotoSpaceClearRecordsInput{Space: remote.String(), Repo: owner.String()},
			&cleared))
		left, err := ts.SpaceStore.ListRecords(t.Context(), remote, owner, nil)
		require.NoError(t, err)
		require.Empty(t, left)
		due, err := ts.SpaceStore.ClaimRepoUpdates(t.Context(), time.Now().Add(time.Minute), 10)
		require.NoError(t, err)
		require.Len(t, due, 1)
		require.Equal(t, remote, due[0].Space)
	})

	t.Run("putRecord replaces a record and createRecord refuses to", func(t *testing.T) {
		put := func(rec map[string]any, create bool) int {
			var out habitat.NetworkHabitatSpacePutRecordOutput
			handler := ts.Server.PutRecord
			if create {
				handler = ts.Server.CreateRecord
			}
			return client.Procedure(handler, habitat.NetworkHabitatSpacePutRecordInput{
				Space: inbox.String(), Repo: owner.String(),
				Collection: "org.atgrp.invite", Rkey: "3kzzzzzzzzzzz", Record: rec,
			}, &out)
		}
		require.Equal(t, http.StatusOK, put(invite, false))
		replaced := map[string]any{
			"$type": "org.atgrp.invite", "createdAt": invite["createdAt"], "message": "hi",
		}
		require.Equal(t, http.StatusOK, put(replaced, false))
		got, err := ts.SpaceStore.GetRecord(
			t.Context(), inbox, owner, "org.atgrp.invite", "3kzzzzzzzzzzz")
		require.NoError(t, err)
		require.Equal(t, "hi", got.Value["message"])
		require.Equal(t, http.StatusBadRequest, put(invite, true))
	})

	t.Run("deleting a record that isn't there is not found", func(t *testing.T) {
		var del habitat.NetworkHabitatSpaceDeleteRecordOutput
		code := client.Procedure(
			ts.Server.DeleteRecord,
			habitat.NetworkHabitatSpaceDeleteRecordInput{
				Space: inbox.String(), Repo: owner.String(),
				Collection: "org.atgrp.invite", Rkey: "3kyyyyyyyyyyy",
			},
			&del,
		)
		require.Equal(t, http.StatusNotFound, code)
	})

	t.Run("applyWrites writes an invite too", func(t *testing.T) {
		var out habitat.NetworkHabitatSpaceApplyWritesOutput
		code := client.Procedure(ts.Server.ApplyWrites, habitat.NetworkHabitatSpaceApplyWritesInput{
			Space: inbox.String(), Repo: owner.String(),
			Writes: []any{map[string]any{
				"$type":      "network.habitat.space.applyWrites#create",
				"collection": "org.atgrp.invite", "value": invite,
			}},
		}, &out)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, out.Results, 1)
	})

	t.Run("any record can be written to a space hosted elsewhere", func(t *testing.T) {
		other := habitat_syntax.ConstructSpaceURI("did:plc:invitee", "network.habitat.group", "x")
		code, _ := create(other, "network.habitat.note", map[string]any{"x": 1})
		require.Equal(t, http.StatusOK, code)
	})

	t.Run("a local invitee's inbox must exist", func(t *testing.T) {
		local, err := ts.Hive.MintIdentity(t.Context(), "localinvitee", "example.com")
		require.NoError(t, err)
		code, _ := create(
			habitat_syntax.ConstructSpaceURI(local.DID, "org.atgrp.inbox", "self"),
			"org.atgrp.invite", invite,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

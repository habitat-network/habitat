package pearserver_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_Space covers the space and memberspace endpoints
// with a single shared TestServer (caller = owner of org), giving each subtest
// its own distinctly-keyed space so they don't interfere on the shared store.
func TestServer_Space(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	client := httpx_testutil.NewTestXRPCClient(t)

	// createGroupSpace reuses the CreateSpace handler via the store
	// (org/owner), so a subtest can seed a space directly with a distinct key.
	createGroupSpace := func(t *testing.T, skey string) habitat_syntax.SpaceURI {
		t.Helper()
		uri, err := ts.SpaceLifecycle.Create(
			t.Context(),
			owner,
			groupTp,
			habitat_syntax.SpaceKey(skey),
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		return uri
	}

	t.Run("create space", func(t *testing.T) {
		t.Run("creates a space with an auto key", func(t *testing.T) {
			var output comatproto.ComAtprotoSpaceCreateSpaceOutput
			code := client.Procedure(
				ts.Server.CreateSpace,
				relationSpaceInput("network.habitat.group", ""),
				&output,
			)
			require.Equal(t, http.StatusOK, code)
			require.Contains(
				t,
				output.Space,
				"at:space/did:plc:owner/network.habitat.group/",
			)
		})

		// Duplicate pins the createSpace endpoint's duplicate handling: it must
		// report the collision as a 400 SpaceAlreadyExists rather than a 500,
		// which requires the handler to translate the store's
		// spaces.ErrSpaceAlreadyExists into the local ErrSpaceAlreadyExists that
		// this handler's errors.Is check actually matches against.
		t.Run("reports a duplicate as SpaceAlreadyExists", func(t *testing.T) {
			_, err := ts.SpaceLifecycle.Create(
				t.Context(),
				owner,
				groupTp,
				"dup",
				spaces.Policy{Type: spaces.PolicyMemberSpace},
			)
			require.NoError(t, err)

			var apiErr atclient.ErrorBody
			code := client.Procedure(
				ts.Server.CreateSpace,
				relationSpaceInput("network.habitat.group", "dup"),
				&apiErr,
			)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "SpaceAlreadyExists", apiErr.Name)
		})
	})

	t.Run("members", func(t *testing.T) {
		t.Run("adds a member", func(t *testing.T) {
			uri := createGroupSpace(t, "add-shared")
			var out struct{}
			code := client.Procedure(
				ts.Server.PutMembers,
				comatproto.ComAtprotoMemberspacePutMembersInput{
					Space: uri.String(),
					Members: []comatproto.ComAtprotoMemberspaceDefsMember{
						{Did: "did:plc:alice", Read: true, Write: true},
					},
				},
				&out,
			)
			require.Equal(t, http.StatusOK, code)

			isMember, err := ts.MemberManager.IsMember(t.Context(), org, uri, alice)
			require.NoError(t, err)
			require.True(t, isMember)
		})

		t.Run("add fails for a missing space", func(t *testing.T) {
			uri := habitat_syntax.ConstructSpaceURI(owner, groupTp, "nonexistent")
			var apiErr atclient.ErrorBody
			code := client.Procedure(
				ts.Server.PutMembers,
				comatproto.ComAtprotoMemberspacePutMembersInput{
					Space: uri.String(),
					Members: []comatproto.ComAtprotoMemberspaceDefsMember{
						{Did: "did:plc:alice", Read: true, Write: true},
					},
				},
				&apiErr,
			)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "SpaceNotFound", apiErr.Name)
		})

		t.Run("removes a member", func(t *testing.T) {
			uri := createGroupSpace(t, "remove-shared")
			err := ts.MemberManager.AddMember(t.Context(), uri, alice)
			require.NoError(t, err)

			var out struct{}
			code := client.Procedure(
				ts.Server.RemoveMembers,
				comatproto.ComAtprotoMemberspaceRemoveMembersInput{
					Space: uri.String(),
					Dids:  []string{"did:plc:alice"},
				},
				&out,
			)
			require.Equal(t, http.StatusOK, code)

			isMember, err := ts.MemberManager.IsMember(t.Context(), org, uri, alice)
			require.NoError(t, err)
			require.False(t, isMember)
		})

		// CannotRemoveOrg pins the removeMember endpoint's 400 mapping for
		// ErrCannotRemoveOrg: the space's own org can never be removed as a
		// member, even by a request that's otherwise authorized to manage
		// members.
		t.Run("cannot remove the space's authority", func(t *testing.T) {
			uri := createGroupSpace(t, "remove-org")
			var out struct{}
			code := client.Procedure(
				ts.Server.RemoveMembers,
				comatproto.ComAtprotoMemberspaceRemoveMembersInput{
					Space: uri.String(),
					Dids:  []string{owner.String()},
				},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code)
		})

		t.Run("lists members", func(t *testing.T) {
			uri := createGroupSpace(t, "list-shared")
			err := ts.MemberManager.AddMember(t.Context(), uri, alice)
			require.NoError(t, err)

			var output comatproto.ComAtprotoMemberspaceListMembersOutput
			code := client.Query(
				ts.Server.ListMembers,
				url.Values{"space": []string{uri.String()}},
				&output,
			)
			require.Equal(t, http.StatusOK, code)

			var dids []string
			for _, m := range output.Members {
				dids = append(dids, m.Did)
			}
			require.ElementsMatch(t, []string{alice.String()}, dids)
		})
	})

	t.Run("space lifecycle", func(t *testing.T) {
		// SpaceLifecycle exercises the full member lifecycle end-to-end:
		// creating a space, writing a record into it, listing it back, adding a
		// second member who also writes, and removing that member again. It pins
		// that RemoveMember revokes the grant and the writer, but keeps the
		// records they wrote.
		coll := syntax.NSID("network.habitat.note")

		var createOutput comatproto.ComAtprotoSpaceCreateSpaceOutput
		createCode := client.Procedure(
			ts.Server.CreateSpace,
			comatproto.ComAtprotoSpaceCreateSpaceInput{
				SpaceType: "network.habitat.group", Skey: "lifecycle-shared",
				// AddMember below needs a memberspace.
				Policy: map[string]any{"$type": spaces.PolicyMemberSpace},
			},
			&createOutput,
		)
		require.Equal(t, http.StatusOK, createCode)
		uri, err := habitat_syntax.ParseSpaceURI(createOutput.Space)
		require.NoError(t, err)

		// PutRecord in the space, as the owner.
		_, _, err = ts.SpaceStore.PutRecord(
			t.Context(),
			uri,
			owner,
			coll,
			"k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
		)
		require.NoError(t, err)

		// It shows up in ListSpaces.
		spaceURIs, err := ts.SpaceStore.ListSpaces(t.Context(), owner, nil, nil)
		require.NoError(t, err)
		require.Contains(t, spaceURIs, uri)

		// Add someone to the space.
		var addOut struct{}
		addCode := client.Procedure(
			ts.Server.PutMembers,
			comatproto.ComAtprotoMemberspacePutMembersInput{
				Space: uri.String(),
				Members: []comatproto.ComAtprotoMemberspaceDefsMember{
					{Did: alice.String(), Read: true, Write: true},
				},
			},
			&addOut,
		)
		require.Equal(t, http.StatusOK, addCode)

		// Alice writes into the space too, so she shows up as a repo.
		_, _, err = ts.SpaceStore.PutRecord(
			t.Context(),
			uri,
			alice,
			coll,
			"k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
		)
		require.NoError(t, err)

		// ListRepos now shows both members.
		repos, err := ts.SpaceStore.ListRepos(t.Context(), uri)
		require.NoError(t, err)
		var repoDIDs []syntax.DID
		for _, r := range repos {
			repoDIDs = append(repoDIDs, r.DID)
		}
		require.ElementsMatch(t, []syntax.DID{owner, alice}, repoDIDs)

		// Remove that member from the space.
		var removeOut struct{}
		removeCode := client.Procedure(
			ts.Server.RemoveMembers,
			comatproto.ComAtprotoMemberspaceRemoveMembersInput{
				Space: uri.String(),
				Dids:  []string{alice.String()},
			},
			&removeOut,
		)
		require.Equal(t, http.StatusOK, removeCode)

		isMember, err := ts.MemberManager.IsMember(t.Context(), org, uri, alice)
		require.NoError(t, err)
		require.False(t, isMember)

		// Removing a member also takes them out of the writer set, so ListRepos
		// drops them; the records they wrote stay.
		repos, err = ts.SpaceStore.ListRepos(t.Context(), uri)
		require.NoError(t, err)
		repoDIDs = nil
		for _, r := range repos {
			repoDIDs = append(repoDIDs, r.DID)
		}
		require.ElementsMatch(t, []syntax.DID{owner}, repoDIDs)
		kept, err := ts.SpaceStore.ListRecords(t.Context(), uri, alice, &coll)
		require.NoError(t, err)
		require.Len(t, kept, 1)
	})

	t.Run("delete space", func(t *testing.T) {
		t.Run("deletes a space", func(t *testing.T) {
			uri := createGroupSpace(t, "to-delete")
			err := ts.MemberManager.AddMember(t.Context(), uri, alice)
			require.NoError(t, err)

			var out struct{}
			code := client.Procedure(
				ts.Server.DeleteSpace,
				comatproto.ComAtprotoSpaceDeleteSpaceInput{Space: uri.String()},
				&out,
			)
			require.Equal(t, http.StatusOK, code)

			_, err = ts.SpaceStore.ListRepos(t.Context(), uri)
			require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
		})

		t.Run("fails for a missing space", func(t *testing.T) {
			uri := habitat_syntax.ConstructSpaceURI(owner, groupTp, "nonexistent")
			var apiErr atclient.ErrorBody
			code := client.Procedure(
				ts.Server.DeleteSpace,
				comatproto.ComAtprotoSpaceDeleteSpaceInput{Space: uri.String()},
				&apiErr,
			)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "SpaceNotFound", apiErr.Name)
		})
	})
}

// TestServer_Space_Unauthorized refuses every credential, so it needs its
// own server.
func TestServer_Space_Unauthorized(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t, pearserver_testutil.WithVerifier(
		authn.ValidatorMethodOAuth, &authntest.Verifier{Err: authn.ErrNoCredential},
	))

	var out struct{}
	code := httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Server.CreateSpace,
		relationSpaceInput("network.habitat.group", ""),
		&out,
	)
	require.Equal(t, http.StatusUnauthorized, code)
}

// TestServer_SpacePolicy covers the com.atproto.space policy lifecycle and
// the memberspace-only member methods. Requests carry their real XRPC path
// because handlers shared with network.habitat pick the namespace from it.
func TestServer_SpacePolicy(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)

	call := func(t *testing.T, h http.HandlerFunc, nsid string, in any) (int, []byte) {
		t.Helper()
		body, err := json.Marshal(in)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/xrpc/"+nsid, bytes.NewReader(body))
		w := httptest.NewRecorder()
		h(w, req)
		return w.Code, w.Body.Bytes()
	}
	create := func(t *testing.T, policy map[string]any) (int, string) {
		t.Helper()
		code, body := call(t, ts.Server.CreateSpace, "com.atproto.space.createSpace",
			map[string]any{"spaceType": "network.habitat.group", "policy": policy})
		var out struct {
			Space string `json:"space"`
		}
		_ = json.Unmarshal(body, &out)
		return code, out.Space
	}

	t.Run("create requires a policy and rejects unsupported ones", func(t *testing.T) {
		code, _ := call(t, ts.Server.CreateSpace, "com.atproto.space.createSpace",
			map[string]any{"spaceType": "network.habitat.group"})
		require.Equal(t, http.StatusBadRequest, code)
		code, _ = create(t, map[string]any{
			"$type": "com.example.other",
		})
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run(
		"only a group creates group spaces, and configuration spaces are reserved",
		func(t *testing.T) {
			atgrp := map[string]any{"$type": "org.atgrp.policy", "grants": []any{}}
			code, body := call(t, ts.Server.CreateSpace, "com.atproto.space.createSpace",
				map[string]any{"spaceType": groupTp, "skey": "self", "policy": atgrp})
			require.Equal(t, http.StatusBadRequest, code, string(body))
			require.Contains(t, string(body), "not a group")
			member := map[string]any{"$type": "com.atproto.memberspace.policy"}
			for _, tp := range []string{"org.atgrp.meta", "org.atgrp.members"} {
				code, body = call(t, ts.Server.CreateSpace, "com.atproto.space.createSpace",
					map[string]any{"spaceType": tp, "skey": "self", "policy": member})
				require.Equal(t, http.StatusBadRequest, code, string(body))
				require.Contains(t, string(body), spaces.ErrReservedSpace.Error())
			}
			code, uri := create(t, member)
			require.Equal(t, http.StatusOK, code)
			code, body = call(t, ts.Server.UpdateSpace, "com.atproto.space.updateSpace",
				map[string]any{"space": uri, "policy": atgrp})
			require.Equal(t, http.StatusBadRequest, code, string(body))
			require.Contains(t, string(body), "UnsupportedPolicy")
		},
	)

	t.Run("the identity space type is reserved to the host", func(t *testing.T) {
		member := map[string]any{"$type": "com.atproto.memberspace.policy"}
		code, body := call(t, ts.Server.CreateSpace, "com.atproto.space.createSpace",
			map[string]any{"spaceType": "network.habitat.identity", "skey": "x", "policy": member})
		require.Equal(t, http.StatusBadRequest, code, string(body))
		require.Contains(t, string(body), "InvalidRequest")
		require.Contains(t, string(body), spaces.ErrReservedSpace.Error())
	})

	t.Run("bridge space types are reserved to the bridge kit", func(t *testing.T) {
		member := map[string]any{"$type": "com.atproto.memberspace.policy"}
		code, body := call(t, ts.Server.CreateSpace, "com.atproto.space.createSpace",
			map[string]any{
				"spaceType": "network.habitat.bridge.fake.room", "skey": "x", "policy": member,
			})
		require.Equal(t, http.StatusBadRequest, code, string(body))
		require.Contains(t, string(body), spaces.ErrReservedSpace.Error())
	})

	t.Run("update replaces the policy and getSpace returns it", func(t *testing.T) {
		code, uri := create(t, map[string]any{"$type": "com.atproto.memberspace.policy"})
		require.Equal(t, http.StatusOK, code)

		code, _ = call(t, ts.Server.UpdateSpace, "com.atproto.space.updateSpace", map[string]any{
			"space": uri,
			"policy": map[string]any{
				"$type": "com.atproto.memberspace.policy", "publicRead": true,
			},
		})
		require.Equal(t, http.StatusOK, code)

		got, err := ts.SpaceStore.GetSpacePolicy(t.Context(), habitat_syntax.SpaceURI(uri))
		require.NoError(t, err)
		require.True(t, got.PublicRead)

		req := httptest.NewRequest(http.MethodGet,
			"/xrpc/com.atproto.space.getSpace?space="+url.QueryEscape(uri), http.NoBody)
		w := httptest.NewRecorder()
		ts.Server.GetSpace(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out struct {
			Space  string         `json:"space"`
			Policy map[string]any `json:"policy"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Equal(t, uri, out.Space)
		require.Equal(t, "com.atproto.memberspace.policy", out.Policy["$type"])
	})

	t.Run("a personalspace has no member list", func(t *testing.T) {
		code, uri := create(t, map[string]any{"$type": "com.atproto.personalspace.policy"})
		require.Equal(t, http.StatusOK, code)
		code, _ = call(t, ts.Server.PutMembers, "com.atproto.memberspace.putMembers",
			map[string]any{"space": uri, "members": []map[string]any{
				{"did": alice.String(), "read": true, "write": true},
			}})
		require.Equal(t, http.StatusBadRequest, code)
	})

	get := func(t *testing.T, h http.HandlerFunc, nsid, space string) (int, []byte) {
		t.Helper()
		req := httptest.NewRequest(
			http.MethodGet, "/xrpc/"+nsid+"?space="+url.QueryEscape(space), http.NoBody,
		)
		w := httptest.NewRecorder()
		h(w, req)
		return w.Code, w.Body.Bytes()
	}
	missing := habitat_syntax.ConstructSpaceURI(owner, groupTp, "nonexistent").String()

	t.Run("listMembers rejects a non-memberspace and a missing space", func(t *testing.T) {
		code, uri := create(t, map[string]any{"$type": "com.atproto.personalspace.policy"})
		require.Equal(t, http.StatusOK, code)
		code, _ = get(t, ts.Server.ListMembers, "com.atproto.memberspace.listMembers", uri)
		require.Equal(t, http.StatusBadRequest, code)
		code, _ = get(t, ts.Server.ListMembers, "com.atproto.memberspace.listMembers", missing)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("getSpace fails for a missing space", func(t *testing.T) {
		code, _ := get(t, ts.Server.GetSpace, "com.atproto.space.getSpace", missing)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("updateSpace rejects bad input", func(t *testing.T) {
		const nsid = "com.atproto.space.updateSpace"
		policy := map[string]any{"$type": "com.atproto.memberspace.policy"}
		code, _ := call(t, ts.Server.UpdateSpace, nsid, map[string]any{"space": missing})
		require.Equal(t, http.StatusBadRequest, code, "missing policy")
		code, _ = call(t, ts.Server.UpdateSpace, nsid,
			map[string]any{"space": "not-a-uri", "policy": policy})
		require.Equal(t, http.StatusBadRequest, code, "bad space uri")
		code, _ = call(t, ts.Server.UpdateSpace, nsid, "not an object")
		require.Equal(t, http.StatusBadRequest, code, "bad body")
		code, _ = call(t, ts.Server.UpdateSpace, nsid, map[string]any{
			"space": missing,
			"policy": map[string]any{
				"$type": "com.example.other",
			},
		})
		require.Equal(t, http.StatusBadRequest, code, "unsupported policy")
		code, _ = call(t, ts.Server.UpdateSpace, nsid,
			map[string]any{"space": missing, "policy": map[string]any{"$type": "bogus"}})
		require.Equal(t, http.StatusBadRequest, code, "invalid policy")
		code, _ = call(t, ts.Server.UpdateSpace, nsid,
			map[string]any{"space": missing, "policy": policy})
		require.Equal(t, http.StatusBadRequest, code, "missing space")
	})
}

// relationSpaceInput is a com.atproto.space.createSpace input using habitat's
// relationspace policy.
func relationSpaceInput(
	spaceType, skey string,
) comatproto.ComAtprotoSpaceCreateSpaceInput {
	return comatproto.ComAtprotoSpaceCreateSpaceInput{
		SpaceType: spaceType,
		Skey:      skey,
		Policy:    map[string]any{"$type": spaces.PolicyRelationSpace},
	}
}

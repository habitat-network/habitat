package pearserver_test

import (
	"bytes"
	"encoding/json"
	"errors"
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
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_GroupSpaces drives createSpace, updateSpace and deleteSpace as a
// group's own account, which manages every space of the group.
func TestServer_GroupSpaces(t *testing.T) {
	cred := &authn.CredentialInfo{Subject: owner, Method: authn.ValidatorMethodOAuth}
	ts := pearserver_testutil.NewTestServer(
		t, pearserver_testutil.WithValidator(authntest.NewSuccessValidator(cred)),
	)
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
		t.Context(),
		atgrp.CreateGroupInput{
			Handle:  "gardeners",
			Creator: owner,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
		},
	)
	require.NoError(t, err)
	cred.Subject = group
	cred.Authorizer = owner
	cred.Scopes = []string{"space:*?collection=*&manage=create&manage=update&manage=delete"}

	call := func(t *testing.T, h http.HandlerFunc, nsid string, in any) (int, string) {
		t.Helper()
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/xrpc/"+nsid, bytes.NewReader(body)))
		return w.Code, w.Body.String()
	}
	policy := func(unlisted bool) map[string]any {
		return map[string]any{
			"$type": "org.atgrp.policy",
			"grants": []any{
				map[string]any{"role": "member", "read": true, "write": true},
			},
			"unlisted": unlisted,
		}
	}

	code, body := call(t, ts.Server.CreateSpace, "com.atproto.space.createSpace",
		map[string]any{"spaceType": "com.example.docs", "skey": "notes", "policy": policy(false)})
	require.Equal(t, http.StatusOK, code, body)
	var created struct {
		Space string `json:"space"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	uri := habitat_syntax.ConstructSpaceURI(group, "com.example.docs", "notes")
	stored, err := ts.SpaceStore.GetSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.Equal(t, spaces.PolicyAtgrp, stored.Type)
	require.False(t, stored.Unlisted)

	code, body = call(t, ts.Server.CreateSpace, "com.atproto.space.createSpace",
		map[string]any{"spaceType": "com.example.docs", "skey": "notes", "policy": policy(false)})
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "SpaceAlreadyExists")

	code, body = call(t, ts.Server.UpdateSpace, "com.atproto.space.updateSpace",
		map[string]any{"space": created.Space, "policy": policy(true)})
	require.Equal(t, http.StatusOK, code, body)
	stored, err = ts.SpaceStore.GetSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.True(t, stored.Unlisted)

	code, body = call(t, ts.Server.UpdateSpace, "com.atproto.space.updateSpace",
		map[string]any{
			"space":  created.Space,
			"policy": map[string]any{"$type": "com.atproto.memberspace.policy"},
		})
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "UnsupportedPolicy")

	members := habitat_syntax.ConstructSpaceURI(group, atgrp.MembersSpaceType, "self")
	code, body = call(t, ts.Server.DeleteSpace, "com.atproto.space.deleteSpace",
		map[string]any{"space": members.String()})
	require.Equal(t, http.StatusForbidden, code, body)

	code, body = call(t, ts.Server.DeleteSpace, "com.atproto.space.deleteSpace",
		map[string]any{"space": created.Space})
	require.Equal(t, http.StatusOK, code, body)
	_, err = ts.SpaceStore.GetSpacePolicy(t.Context(), uri)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

// TestServer_GroupSpacesCheckTheSession checks createSpace and deleteSpace
// made as a group against the session's scopes and its authorizer's live
// roles.
func TestServer_GroupSpacesCheckTheSession(t *testing.T) {
	cred := &authn.CredentialInfo{Subject: owner, Method: authn.ValidatorMethodOAuth}
	ts := pearserver_testutil.NewTestServer(
		t, pearserver_testutil.WithValidator(authntest.NewSuccessValidator(cred)),
	)
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
		t.Context(),
		atgrp.CreateGroupInput{
			Handle:  "gardeners",
			Creator: owner,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
		},
	)
	require.NoError(t, err)
	plain := syntax.DID("did:plc:plain")
	_, err = atgrp.NewStore(ts.DB, ts.SpaceStore).CreateMembership(
		t.Context(), group, plain, []string{atgrp.MemberRole},
	)
	require.NoError(t, err)
	cred.Subject = group
	manage := []string{"space:*?collection=*&manage=create&manage=update&manage=delete"}
	readOnly := []string{"space:*?collection=*"}

	call := func(t *testing.T, h http.HandlerFunc, nsid string, in any) (int, string) {
		t.Helper()
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/xrpc/"+nsid, bytes.NewReader(body)))
		return w.Code, w.Body.String()
	}
	uriOf := func(skey string) habitat_syntax.SpaceURI {
		return habitat_syntax.ConstructSpaceURI(
			group, "com.example.docs", habitat_syntax.SpaceKey(skey),
		)
	}
	create := func(t *testing.T, skey string) (int, string) {
		t.Helper()
		return call(t, ts.Server.CreateSpace, "com.atproto.space.createSpace", map[string]any{
			"spaceType": "com.example.docs", "skey": skey,
			"policy": map[string]any{
				"$type": "org.atgrp.policy",
				"grants": []any{
					map[string]any{"role": "member", "read": true, "write": true},
				},
			},
		})
	}
	remove := func(t *testing.T, skey string) (int, string) {
		t.Helper()
		return call(t, ts.Server.DeleteSpace, "com.atproto.space.deleteSpace",
			map[string]any{"space": uriOf(skey).String()})
	}
	exists := func(t *testing.T, skey string) bool {
		t.Helper()
		_, err := ts.SpaceStore.GetSpacePolicy(t.Context(), uriOf(skey))
		if errors.Is(err, spaces.ErrSpaceNotFound) {
			return false
		}
		require.NoError(t, err)
		return true
	}

	// A member whose roles don't manage spaces can't make one, even with a
	// token that asks for it.
	cred.Authorizer, cred.Scopes = plain, manage
	code, body := create(t, "plain")
	require.Equal(t, http.StatusForbidden, code, body)
	require.False(t, exists(t, "plain"))
	// An administrator's token must hold manage=create.
	cred.Authorizer, cred.Scopes = owner, readOnly
	code, body = create(t, "narrow")
	require.Equal(t, http.StatusForbidden, code, body)
	require.False(t, exists(t, "narrow"))
	// A group session needs an authorizer.
	cred.Authorizer, cred.Scopes = "", manage
	code, body = create(t, "nobody")
	require.Equal(t, http.StatusForbidden, code, body)
	require.False(t, exists(t, "nobody"))

	cred.Authorizer, cred.Scopes = owner, manage
	code, body = create(t, "notes")
	require.Equal(t, http.StatusOK, code, body)

	cred.Authorizer, cred.Scopes = plain, manage
	code, body = remove(t, "notes")
	require.Equal(t, http.StatusForbidden, code, body)
	cred.Authorizer, cred.Scopes = owner, readOnly
	code, body = remove(t, "notes")
	require.Equal(t, http.StatusForbidden, code, body)
	cred.Authorizer, cred.Scopes = "", manage
	code, body = remove(t, "notes")
	require.Equal(t, http.StatusForbidden, code, body)
	require.True(t, exists(t, "notes"))

	cred.Authorizer, cred.Scopes = owner, manage
	code, body = remove(t, "notes")
	require.Equal(t, http.StatusOK, code, body)
	require.False(t, exists(t, "notes"))
}

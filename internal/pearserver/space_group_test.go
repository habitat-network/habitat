package pearserver_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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

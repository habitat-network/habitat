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

func TestServerAtgrpGroupSessionWritesAreCheckedAgainstTheAuthorizer(t *testing.T) {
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
	members := atgrp.MembersSpace(group)
	cred.Subject = group
	cred.Scopes = []string{"space:*?collection=*&manage=create&manage=update&manage=delete"}

	putRole := func(rkey string) int {
		body, err := json.Marshal(map[string]any{
			"space": members.String(), "repo": group.String(),
			"collection": atgrp.RoleCollection, "rkey": rkey,
			"record": map[string]any{
				"$type": atgrp.RoleCollection, "displayName": "Helper",
			},
		})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		ts.Server.PutRecord(w, httptest.NewRequest(
			http.MethodPost, "/xrpc/com.atproto.space.putRecord", bytes.NewReader(body),
		))
		return w.Code
	}

	cred.Authorizer = plain
	require.Equal(t, http.StatusForbidden, putRole("helper"))
	cred.Authorizer = owner
	require.Equal(t, http.StatusOK, putRole("helper"))

	cred.Authorizer = ""
	require.Equal(t, http.StatusForbidden, putRole("other"))
}

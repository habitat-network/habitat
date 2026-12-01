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
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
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

func TestServerAtgrpGuardRefusesUnsupportedWriters(t *testing.T) {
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
	members := atgrp.MembersSpace(group)

	write := func(repo syntax.DID) int {
		body, err := json.Marshal(map[string]any{
			"space": members.String(), "repo": repo.String(),
			"collection": atgrp.RoleCollection, "rkey": "helper",
			"record": map[string]any{"$type": atgrp.RoleCollection},
		})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		ts.Server.PutRecord(w, httptest.NewRequest(
			http.MethodPost, "/xrpc/com.atproto.space.putRecord", bytes.NewReader(body),
		))
		return w.Code
	}

	// The group writes only through an OAuth session.
	cred.Subject, cred.Method = group, authn.ValidatorMethodServiceAuth
	require.Equal(t, http.StatusForbidden, write(group))

	// A member in their own name writes nothing but a confirmation.
	cred.Subject, cred.Method = owner, authn.ValidatorMethodOAuth
	require.Equal(t, http.StatusForbidden, write(owner))
}

func TestServerAtgrpGroupSessionDeletesAreChecked(t *testing.T) {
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
	groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
	plain := syntax.DID("did:plc:plain")
	_, err = groups.CreateMembership(t.Context(), group, plain, []string{atgrp.MemberRole})
	require.NoError(t, err)
	members := atgrp.MembersSpace(group)
	cred.Subject = group
	cred.Scopes = []string{"space:*?collection=*&manage=create&manage=update&manage=delete"}

	deleteRecord := func(collection, rkey string) int {
		body, err := json.Marshal(map[string]any{
			"space": members.String(), "repo": group.String(),
			"collection": collection, "rkey": rkey,
		})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		ts.Server.DeleteRecord(w, httptest.NewRequest(
			http.MethodPost, "/xrpc/com.atproto.space.deleteRecord", bytes.NewReader(body),
		))
		return w.Code
	}

	// A member who can't manage roles can't delete one through the group.
	cred.Authorizer = plain
	require.Equal(t, http.StatusForbidden, deleteRecord(atgrp.RoleCollection, atgrp.AdminRole))
	// Memberships end by leaving or ejection, never by a group delete, so not
	// even an administrator can remove the last administrator this way.
	cred.Authorizer = owner
	require.Equal(t,
		http.StatusForbidden, deleteRecord(atgrp.MembershipCollection, owner.String()))
	// A role still held by a member can't be deleted.
	require.Equal(t, http.StatusBadRequest, deleteRecord(atgrp.RoleCollection, atgrp.MemberRole))
	// An unused role is deleted when the authorizer may manage roles.
	_, _, err = ts.SpaceStore.PutRecord(
		t.Context(), members, group, atgrp.RoleCollection, "helper",
		spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": atgrp.RoleCollection, "displayName": "Helper",
		}),
	)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, deleteRecord(atgrp.RoleCollection, "helper"))
	_, err = ts.SpaceStore.GetRecord(t.Context(), members, group, atgrp.RoleCollection, "helper")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)

	access, err := groups.LoadAccess(t.Context(), group, owner)
	require.NoError(t, err)
	require.Contains(t, access.Roles, atgrp.AdminRole)
	membership, err := groups.GetMembership(t.Context(), group, plain)
	require.NoError(t, err)
	require.Equal(t, []string{atgrp.MemberRole}, membership.Roles)
}

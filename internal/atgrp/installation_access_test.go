package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	channelType    = "com.example.channel"
	readChannels   = "space:" + channelType + "?action=read"
	readChannelOne = "space:" + channelType + "?skey=one&action=read"
	otherApp       = groupactor.ClientID("https://other.example.com/client-metadata.json")
)

// install installs testApp on testGroup for scopes and returns it as an actor.
func install(t *testing.T, s *Store, scopes ...string) groupactor.Installation {
	t.Helper()
	app, err := s.Install(t.Context(), approval(scopes...))
	require.NoError(t, err)
	return groupactor.Installation{ID: app.ID, ClientID: app.ClientID}
}

// memberPolicy grants the member role read and write.
var memberPolicy = spaces.Policy{Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{
	{Role: MemberRole, Read: true, Write: true},
}}

func TestInstallationPermissionsAreLive(t *testing.T) {
	s, repo := canonicalMembers(t)
	ctx := t.Context()
	one, err := s.CreateSpace(ctx, testGroup, channelType, "one", memberPolicy)
	require.NoError(t, err)
	two, err := s.CreateSpace(ctx, testGroup, channelType, "two", memberPolicy)
	require.NoError(t, err)
	app := install(t, s, readChannels)
	reads := func(actor groupactor.Actor, space habitat_syntax.SpaceURI, token ...string) scope.Read {
		t.Helper()
		got, err := s.SessionPermissions(ctx, testGroup, actor, held(token), space)
		require.NoError(t, err)
		return got.ReadAccess(space)
	}

	require.Equal(t, scope.ReadAll, reads(app, one, readChannels))
	require.Equal(t, scope.ReadAll, reads(app, two, readChannels))
	require.Equal(t, scope.ReadAll, reads(app, one, readChannelOne))
	require.Equal(t, scope.ReadNone, reads(app, two, readChannelOne), "the token is narrower")

	// The record is the ceiling, whatever the token says.
	all := "space:*?collection=*&manage=create&manage=update&manage=delete"
	got, err := s.SessionPermissions(ctx, testGroup, app, held([]string{all}), one)
	require.NoError(t, err)
	require.Equal(t, scope.ReadAll, got.ReadAccess(one))
	require.False(t, got.WritesIn(one))
	require.False(t, got.AllowsManage(one, scope.ActionUpdate))
	require.Equal(t, scope.ReadNone, reads(app, MembersSpace(testGroup), all))

	stale := groupactor.Installation{ID: "stale", ClientID: testApp}
	require.Equal(t, scope.ReadNone, reads(stale, one, readChannels))
	unknown := groupactor.Installation{ID: app.ID, ClientID: otherApp}
	require.Equal(t, scope.ReadNone, reads(unknown, one, readChannels))
	require.Equal(t, scope.ReadNone, reads(nil, one, readChannels))

	require.NoError(t, s.SetInstallationPaused(ctx, testGroup, testApp, true))
	require.Equal(t, scope.ReadNone, reads(app, one, readChannels), "paused")
	require.NoError(t, s.SetInstallationPaused(ctx, testGroup, testApp, false))
	require.Equal(t, scope.ReadAll, reads(app, one, readChannels), "resumed")
	require.NoError(t, s.RemoveInstallation(ctx, testGroup, testApp))
	require.Equal(t, scope.ReadNone, reads(app, one, readChannels), "removed")

	// A record that can't be read is an error, not a missing one.
	rkey, err := habitat_syntax.AppAccessRkey(string(testApp))
	require.NoError(t, err)
	_, _, err = repo.PutRecord(
		ctx, MembersSpace(testGroup), testGroup, habitat_syntax.InstallationCollection, rkey,
		spaces_testutil.MustMarshalRecord(t, habitat_api.NetworkHabitatAppInstallation{
			Id: string(app.ID), ClientId: string(testApp), Scopes: []string{readChannels},
			Status: "unheard-of",
		}),
	)
	require.NoError(t, err)
	for _, actor := range []groupactor.Actor{
		app, groupactor.Member{DID: creator, ClientID: testApp},
	} {
		_, err = s.LoadActorAccess(ctx, testGroup, actor)
		require.ErrorIs(t, err, ErrInvalidRecord)
	}
}

func TestInstallationActsOnlyWithinItsSlice(t *testing.T) {
	s, _ := canonicalMembers(t)
	ctx := t.Context()
	admit(t, s, member, MemberRole)
	app := install(
		t, s,
		"space:"+channelType+"?collection=*&manage=create&manage=update&manage=delete",
	)
	// The token claims everything: only the record holds the app back.
	token := held([]string{
		"space:*?collection=*&manage=create&manage=update&manage=delete",
	})

	uri, err := s.CreateSpaceAs(ctx, testGroup, app, token, channelType, "one", memberPolicy)
	require.NoError(t, err)
	message := spaces.Write{
		Action: spaces.WriteCreate, Collection: "com.example.message", Rkey: "hello",
		Value: spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": "com.example.message", "text": "hello",
		}),
	}
	results, err := s.ApplyGroupWrites(ctx, uri, app, token, []spaces.Write{message})
	require.NoError(t, err)
	require.Len(t, results, 1)

	_, err = s.CreateSpaceAs(ctx, testGroup, app, token, docsType, "docs", memberPolicy)
	require.ErrorIs(t, err, ErrWriteForbidden, "another type of space")
	docs, err := s.CreateSpace(ctx, testGroup, docsType, "docs", memberPolicy)
	require.NoError(t, err)
	_, err = s.ApplyGroupWrites(ctx, docs, app, token, []spaces.Write{message})
	require.ErrorIs(t, err, ErrWriteForbidden)
	require.ErrorIs(t, s.DeleteSpaceAs(ctx, docs, app, token), ErrWriteForbidden)

	members := MembersSpace(testGroup)
	role := roleWrite(t, "helper", atgrp_api.OrgAtgrpRole{})
	role.Action = spaces.WriteCreate
	for name, write := range map[string]spaces.Write{
		"role":       role,
		"membership": membershipWrite(t, s, member, MemberRole, AdminRole),
	} {
		_, err = s.ApplyGroupWrites(ctx, members, app, token, []spaces.Write{write})
		require.ErrorIs(t, err, ErrWriteForbidden, name)
	}
	require.ErrorIs(
		t, s.UpdateSpacePolicyAs(ctx, members, app, token, memberPolicy), ErrWriteForbidden)

	// It may update its own space, but holds no role to grant and can't make
	// the space public.
	require.NoError(t, s.UpdateSpacePolicyAs(ctx, uri, app, token, memberPolicy))
	granting, public := memberPolicy, memberPolicy
	granting.Grants = append(
		[]spaces.AtgrpGrant{{Role: AdminRole, Read: true}}, memberPolicy.Grants...)
	public.PublicRead = true
	for name, policy := range map[string]spaces.Policy{"grant": granting, "public": public} {
		err = s.UpdateSpacePolicyAs(ctx, uri, app, token, policy)
		require.ErrorIs(t, err, ErrWriteForbidden, name)
	}

	// It acts for the group without being a member who could run it.
	access, err := s.LoadActorAccess(ctx, testGroup, app)
	require.NoError(t, err)
	require.False(t, access.Member)
	require.Empty(t, access.Roles)
	require.False(t, access.CanAssignRole(MemberRole))
	require.False(t, access.canRecover(members, memberPolicy))
	require.ErrorIs(t, s.Leave(ctx, testGroup, creator), ErrLastAdmin)

	require.NoError(t, s.DeleteSpaceAs(ctx, uri, app, token))
	_, err = s.spaces.GetSpacePolicy(ctx, uri)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

// The group's protocol records mean what they say only where the protocol puts
// them, so an app may not write them elsewhere, whatever its slice names.
func TestInstallationWritesNoProtocolRecords(t *testing.T) {
	s, repo := canonicalMembers(t)
	ctx := t.Context()
	docs, err := repo.CreateSpace(ctx, testGroup, channelType, "docs",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	slice := "space:" + channelType + "?collection=*"
	app := install(t, s, slice)
	token := held([]string{slice})
	write := func(by groupactor.Actor, collection syntax.NSID, action spaces.WriteAction) error {
		return s.AuthorizeSessionWrites(ctx, docs, testGroup, by, token, []spaces.Write{
			{Action: spaces.WriteCreate, Collection: "com.example.message", Rkey: "hello"},
			{Action: action, Collection: collection, Rkey: "hello"},
		})
	}
	for _, action := range []spaces.WriteAction{
		spaces.WriteCreate, spaces.WriteUpdate, spaces.WritePut, spaces.WriteDelete,
	} {
		require.NoError(t, write(app, "com.example.message", action))
		for _, collection := range []syntax.NSID{
			RoleCollection, MembershipCollection, CredentialRolePolicyCollection,
			"org.atgrp.about", "org.atgrp.config", "org.atgrp.invite",
			"com.atproto.label.record", habitat_syntax.SpacePolicyCollection,
		} {
			require.ErrorIs(t, write(app, collection, action), ErrWriteForbidden, collection)
			// A member's session is held to its scopes alone here, as before.
			require.NoError(t, write(groupactor.Member{DID: creator}, collection, action))
		}
	}
}

func TestInstallingEndsTheAppsGroupSessions(t *testing.T) {
	s, _ := canonicalMembers(t)
	ctx := t.Context()
	channel, err := s.CreateSpace(ctx, testGroup, channelType, "one", memberPolicy)
	require.NoError(t, err)
	token := held([]string{"space:" + channelType + "?collection=*"})
	session := func(client groupactor.ClientID) groupactor.Member {
		return groupactor.Member{DID: creator, ClientID: client}
	}
	requireActs := func(actor groupactor.Actor, want bool, when string) {
		t.Helper()
		got, err := s.SessionPermissions(ctx, testGroup, actor, token, channel)
		require.NoError(t, err, when)
		require.Equal(t, want, len(got.Scopes()) > 0, when)
		acts, err := s.ActsForGroup(ctx, testGroup, actor)
		require.NoError(t, err, when)
		require.Equal(t, want, acts, when)
	}

	requireActs(session(testApp), true, "before the app is installed")
	install(t, s, readChannels)
	requireActs(session(testApp), false, "installed")
	require.NoError(t, s.SetInstallationPaused(ctx, testGroup, testApp, true))
	requireActs(session(testApp), false, "paused")
	require.NoError(t, s.RemoveInstallation(ctx, testGroup, testApp))
	requireActs(session(testApp), false, "removed")

	requireActs(session(otherApp), true, "another app")
	requireActs(session(""), true, "no app")
	requireActs(nil, false, "nobody")
	requireActs(groupactor.Member{ClientID: otherApp}, false, "no member")
	requireActs(groupactor.Member{DID: testGroup}, false, "the group itself")
}

// Each checks its actor itself, since a pause or an installation can land
// between the caller's own check and the change.
func TestGroupChangesRefuseAnActorThatMayNotAct(t *testing.T) {
	s, _ := canonicalMembers(t)
	ctx := t.Context()
	slice := "space:" + channelType + "?collection=*&manage=create&manage=update&manage=delete"
	token := held([]string{slice})
	uri, err := s.CreateSpace(ctx, testGroup, channelType, "one", memberPolicy)
	require.NoError(t, err)
	message := spaces.Write{
		Action: spaces.WriteCreate, Collection: "com.example.message", Rkey: "hello",
		Value: spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": "com.example.message", "text": "hello",
		}),
	}
	changes := []struct {
		name string
		do   func(groupactor.Actor) error
	}{
		{"write", func(by groupactor.Actor) error {
			_, err := s.ApplyGroupWrites(ctx, uri, by, token, []spaces.Write{message})
			return err
		}},
		{"create", func(by groupactor.Actor) error {
			_, err := s.CreateSpaceAs(ctx, testGroup, by, token, channelType, "two", memberPolicy)
			return err
		}},
		{"update", func(by groupactor.Actor) error {
			return s.UpdateSpacePolicyAs(ctx, uri, by, token, memberPolicy)
		}},
		{"delete", func(by groupactor.Actor) error {
			return s.DeleteSpaceAs(ctx, uri, by, token)
		}},
	}
	app := install(t, s, slice)
	require.NoError(t, s.SetInstallationPaused(ctx, testGroup, testApp, true))
	for name, actor := range map[string]groupactor.Actor{
		"the app's old session": groupactor.Member{DID: creator, ClientID: testApp},
		"a paused installation": app,
	} {
		for _, change := range changes {
			require.ErrorIs(t, change.do(actor), ErrWriteForbidden, "%s: %s", name, change.name)
		}
	}

	// Resumed, the installation may make every one of them.
	require.NoError(t, s.SetInstallationPaused(ctx, testGroup, testApp, false))
	for _, change := range changes {
		require.NoError(t, change.do(app), change.name)
	}
}

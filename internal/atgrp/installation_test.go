package atgrp

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	testApp    groupactor.ClientID = "https://app.example.com/client-metadata.json"
	readDocs                       = "space:com.example.docs?action=read"
	readCalls                      = "space:com.example.calls?action=read"
	otherAdmin                     = syntax.DID("did:plc:otheradmin")
)

// approval is creator approving testApp on testGroup now for scopes.
func approval(scopes ...string) InstallInput {
	return InstallInput{
		Group: testGroup, ClientID: testApp, Scopes: scopes,
		ApprovedBy: creator, ApprovedAt: time.Now().UTC().Round(0),
	}
}

func TestInstallLifecycle(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	admit(t, s, otherAdmin, AdminRole)
	stored := func() InstalledApp {
		t.Helper()
		app, err := s.InstalledApp(ctx, testGroup, testApp)
		require.NoError(t, err)
		return app
	}

	_, err := s.InstalledApp(ctx, testGroup, testApp)
	require.ErrorIs(t, err, ErrNotInstalled)
	require.ErrorIs(t, s.SetInstallationPaused(ctx, testGroup, testApp, true), ErrNotInstalled)
	require.ErrorIs(t, s.RemoveInstallation(ctx, testGroup, testApp), ErrNotInstalled)

	in := approval("atproto", readDocs)
	first, err := s.Install(ctx, in)
	require.NoError(t, err)
	require.NotEmpty(t, first.ID)
	require.Equal(t, InstalledApp{
		ID: first.ID, ClientID: testApp, Scopes: []string{"atproto", readDocs},
		Status: InstallationActive, ApprovedBy: creator, ApprovedAt: in.ApprovedAt,
	}, first)
	require.Equal(t, first, stored())

	// Approving again replaces the slice and the approver, not the ID.
	in = approval(readCalls)
	in.ApprovedBy = otherAdmin
	again, err := s.Install(ctx, in)
	require.NoError(t, err)
	require.Equal(t, InstalledApp{
		ID: first.ID, ClientID: testApp, Scopes: []string{readCalls},
		Status: InstallationActive, ApprovedBy: otherAdmin, ApprovedAt: in.ApprovedAt,
	}, again)
	require.Equal(t, again, stored())

	// A paused app stays paused when it is approved again.
	require.NoError(t, s.SetInstallationPaused(ctx, testGroup, testApp, true))
	require.Equal(t, InstallationPaused, stored().Status)
	paused, err := s.Install(ctx, approval(readDocs))
	require.NoError(t, err)
	require.Equal(t, InstallationPaused, paused.Status)
	require.Equal(t, first.ID, paused.ID)
	require.Equal(t, []string{readDocs}, paused.Scopes)
	require.NoError(t, s.SetInstallationPaused(ctx, testGroup, testApp, false))
	require.Equal(t, InstallationActive, stored().Status)

	// Removal keeps the record and can't be paused or resumed away.
	require.NoError(t, s.RemoveInstallation(ctx, testGroup, testApp))
	removed := stored()
	require.Equal(t, InstallationRemoved, removed.Status)
	require.Equal(t, first.ID, removed.ID)
	require.False(t, removed.RemovedAt.IsZero())
	for _, pause := range []bool{true, false} {
		require.ErrorIs(
			t, s.SetInstallationPaused(ctx, testGroup, testApp, pause), ErrNotInstalled)
	}
	require.ErrorIs(t, s.RemoveInstallation(ctx, testGroup, testApp), ErrNotInstalled)
	require.Equal(t, removed, stored())

	// Installing after a removal is a new installation.
	in = approval(readDocs)
	in.ApprovedAt = removed.RemovedAt.Add(time.Second)
	fresh, err := s.Install(ctx, in)
	require.NoError(t, err)
	require.Equal(t, InstallationActive, fresh.Status)
	require.NotEqual(t, first.ID, fresh.ID)
	require.Zero(t, fresh.RemovedAt)
	require.Equal(t, fresh, stored())
}

func TestListInstalledApps(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	apps, err := s.ListInstalledApps(ctx, testGroup)
	require.NoError(t, err)
	require.Empty(t, apps)

	first, err := s.Install(ctx, approval(readDocs))
	require.NoError(t, err)
	other := approval(readCalls)
	other.ClientID = "https://other.example.com/client-metadata.json"
	_, err = s.Install(ctx, other)
	require.NoError(t, err)
	require.NoError(t, s.RemoveInstallation(ctx, testGroup, other.ClientID))
	second, err := s.InstalledApp(ctx, testGroup, other.ClientID)
	require.NoError(t, err)

	apps, err = s.ListInstalledApps(ctx, testGroup)
	require.NoError(t, err)
	require.ElementsMatch(t, []InstalledApp{first, second}, apps, "removed ones are listed too")
}

func TestInstallNeedsTheInstallMethod(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	admit(t, s, member, MemberRole)
	admit(t, s, otherAdmin, AdminRole)
	allowed, err := s.AllowsMethod(ctx, testGroup, otherAdmin, installMethod)
	require.NoError(t, err)
	require.True(t, allowed)
	require.NoError(t, s.DeleteMembership(ctx, testGroup, otherAdmin))

	for name, approver := range map[string]syntax.DID{
		"a plain member":    member,
		"someone who left":  otherAdmin,
		"a stranger":        "did:plc:stranger",
		"nobody":            "",
		"the group account": testGroup,
	} {
		t.Run(name, func(t *testing.T) {
			in := approval(readDocs)
			in.ApprovedBy = approver
			_, err := s.Install(ctx, in)
			require.ErrorIs(t, err, ErrMayNotInstall)
			_, err = s.InstalledApp(ctx, testGroup, testApp)
			require.ErrorIs(t, err, ErrNotInstalled)
		})
	}
}

func TestInstallRefusesScopesNoAppMayHold(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	_, err := s.Install(ctx, approval(readDocs, "rpc:com.example.ping?aud=*"))
	require.ErrorIs(t, err, ErrInstallationScope)
	_, err = s.InstalledApp(ctx, testGroup, testApp)
	require.ErrorIs(t, err, ErrNotInstalled)
}

func TestRemovalBeatsAnEarlierApproval(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	_, err := s.Install(ctx, approval(readDocs))
	require.NoError(t, err)
	require.NoError(t, s.RemoveInstallation(ctx, testGroup, testApp))
	removed, err := s.InstalledApp(ctx, testGroup, testApp)
	require.NoError(t, err)

	// However close the two were.
	for _, before := range []time.Duration{0, time.Nanosecond, time.Hour} {
		in := approval(readDocs)
		in.ApprovedAt = removed.RemovedAt.Add(-before)
		_, err = s.Install(ctx, in)
		require.ErrorIs(t, err, ErrRemovedSinceApproval)
	}
	after, err := s.InstalledApp(ctx, testGroup, testApp)
	require.NoError(t, err)
	require.Equal(t, removed, after)
}

// An approval redeemed late never replaces a newer one, even when the app was
// removed and installed again in between.
func TestInstallRefusesASupersededApproval(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	wide := approval(readDocs, readCalls)
	_, err := s.Install(ctx, wide)
	require.NoError(t, err)
	refused := func(want InstalledApp) {
		t.Helper()
		_, err := s.Install(ctx, wide)
		require.ErrorIs(t, err, ErrApprovalSuperseded)
		got, err := s.InstalledApp(ctx, testGroup, testApp)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}

	narrow := approval(readDocs)
	narrow.ApprovedAt = wide.ApprovedAt.Add(time.Nanosecond)
	app, err := s.Install(ctx, narrow)
	require.NoError(t, err)
	refused(app)
	// The same approval again is not an older one.
	_, err = s.Install(ctx, narrow)
	require.NoError(t, err)

	require.NoError(t, s.RemoveInstallation(ctx, testGroup, testApp))
	removed, err := s.InstalledApp(ctx, testGroup, testApp)
	require.NoError(t, err)
	narrow.ApprovedAt = removed.RemovedAt.Add(time.Second)
	app, err = s.Install(ctx, narrow)
	require.NoError(t, err)
	refused(app)
}

func TestInstalledAppRefusesAnUnknownStatus(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	rkey, err := habitat_syntax.AppAccessRkey(string(testApp))
	require.NoError(t, err)
	for _, status := range []string{"", "Active", "suspended"} {
		_, _, err = repo.PutRecord(
			ctx, MembersSpace(testGroup), testGroup, habitat_syntax.InstallationCollection, rkey,
			spaces_testutil.MustMarshalRecord(t, habitat_api.NetworkHabitatAppInstallation{
				Id: "one", ClientId: string(testApp), Scopes: []string{readDocs}, Status: status,
				ApprovedBy: creator.String(), ApprovedAt: time.Now().UTC().Format(time.RFC3339),
			}))
		require.NoError(t, err)
		_, err = s.InstalledApp(ctx, testGroup, testApp)
		require.ErrorIs(t, err, ErrInvalidRecord, status)
	}
}

// Only the group's own record in its members space installs an app.
func TestInstallationRecordCountsOnlyInTheMembersSpace(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	docs, err := s.CreateSpace(ctx, testGroup, docsType, "docs", spaces.Policy{
		Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: MemberRole, Read: true}},
	})
	require.NoError(t, err)
	rkey, err := habitat_syntax.AppAccessRkey(string(testApp))
	require.NoError(t, err)
	value := spaces_testutil.MustMarshalRecord(t, habitat_api.NetworkHabitatAppInstallation{
		Id: "forged", ClientId: string(testApp), Scopes: []string{readDocs}, Status: "active",
		ApprovedBy: creator.String(), ApprovedAt: time.Now().UTC().Format(time.RFC3339),
	})
	for _, at := range []struct {
		space habitat_syntax.SpaceURI
		repo  syntax.DID
	}{{docs, testGroup}, {MembersSpace(testGroup), creator}} {
		_, _, err = repo.PutRecord(
			ctx, at.space, at.repo, habitat_syntax.InstallationCollection, rkey, value)
		require.NoError(t, err)
	}

	_, err = s.InstalledApp(ctx, testGroup, testApp)
	require.ErrorIs(t, err, ErrNotInstalled)
	apps, err := s.ListInstalledApps(ctx, testGroup)
	require.NoError(t, err)
	require.Empty(t, apps)
}

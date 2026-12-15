package main

import (
	"context"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/pearapp"
	"github.com/habitat-network/habitat/internal/pearserver"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// fakeRegistry registers the bridge's fake connector over src.
func fakeRegistry(src *bridgetest.Source) *bridge.Registry {
	r := bridge.NewRegistry()
	r.Register(bridgetest.SourceName, func(bridge.Connection) (bridge.Connector, error) {
		return bridgetest.NewFakeConnector(src), nil
	})
	return r
}

// jobCount counts the queued jobs of kind.
func jobCount(t *testing.T, app *pearapp.App, kind string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, app.DB.WithContext(t.Context()).
		Table("river_job").Where("kind = ?", kind).Count(&n).Error)
	return n
}

// Pear's components wire phase 2 in end to end: a membership written
// through the production store queues the bridge's member job, the login
// router attests links into the observed index, the host links accounts
// through its callback, the link resolver turns a linked email into a
// member the connector grants, and discovery lists that member's space.
func TestPearStartsWithIdentityLinks(t *testing.T) {
	ctx := t.Context()
	oauth := bridgetest.NewOAuthServer(t)
	src := bridgetest.NewSource()
	src.SetOAuth(oauth)
	// The fake source's OAuth server listens on loopback.
	app := newSQLiteApp(t, fakeRegistry(src), "--"+fAllowPrivateNets)
	require.NotNil(t, app.Bridge)
	require.NotNil(t, app.BridgeDiscovery)
	require.NotNil(t, app.LoginRouter)
	require.NotNil(t, app.LoginRouter.Links, "the login router attests no links")

	const (
		admin  = syntax.DID("did:plc:identityadmin")
		member = syntax.DID("did:plc:mia")
		email  = "mia@acme.example"
	)
	group, err := atgrp.NewProvisioner(app.DB, app.SpacesStore, app.Hive).CreateGroup(
		ctx, atgrp.CreateGroupInput{
			Handle: "identitygroup", Creator: admin,
			About: atgrp_api.OrgAtgrpAbout{DisplayName: "Acme"},
		},
	)
	require.NoError(t, err)
	conn, err := app.Bridge.CreateConnection(
		ctx, group, bridgetest.SourceName, "fake", nil, nil, bridge.ConnectionOptions{},
	)
	require.NoError(t, err)
	checks, err := app.Bridge.Enable(ctx, conn.ID)
	require.NoError(t, err)
	for _, c := range checks {
		require.True(t, c.OK, "check %s: %s", c.Name, c.Detail)
	}

	// The observer is on the production spaces store: admitting a member
	// queues the bridge's member job in the write.
	require.Zero(t, jobCount(t, app, bridge.MemberChangedArgs{}.Kind()))
	require.NoError(t, app.Groups.Admit(ctx, group, member))
	require.Equal(t, int64(1), jobCount(t, app, bridge.MemberChangedArgs{}.Kind()))

	// The login router's link store writes through the observed store: the
	// oidc link is indexed, and its link job queued.
	require.NoError(t, app.LoginRouter.Links.AttestOIDC(
		ctx, group, member, email, login.GoogleIssuer,
	))
	require.Equal(t, int64(1), jobCount(t, app, bridge.LinkChangedArgs{}.Kind()))
	var indexed []bridge.LinkRow
	require.NoError(t, app.DB.WithContext(ctx).
		Where(&bridge.LinkRow{Group: group, Kind: bridge.PrincipalEmail, Value: email}).
		Find(&indexed).Error)
	require.Len(t, indexed, 1, "the oidc link was not indexed")
	require.Equal(t, member, indexed[0].DID)
	require.Equal(t, bridge.MethodOIDC, indexed[0].Method)

	// Account linking is configured, with pear's callback.
	authURL, err := app.Bridge.StartAccountLink(ctx, group, member, conn.ID)
	require.NoError(t, err)
	parsed, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t,
		"https://localhost"+pearserver.BridgeLinkCallbackPath,
		parsed.Query().Get("redirect_uri"),
	)
	state, code := oauth.SignIn(t, authURL, "U1")
	pending, err := app.Bridge.CompleteAccountLink(ctx, state, code)
	require.NoError(t, err)
	linked, err := app.Bridge.ConfirmAccountLink(ctx, pending.Token)
	require.NoError(t, err)
	require.Equal(t, member, linked.DID)
	accounts, err := app.Bridge.AccountLinks(ctx, group, member)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	require.Equal(t, "U1", accounts[0].Value)

	// The link resolver turns the linked email into a member: a crawl grants
	// mia the room, and discovery lists it for her.
	src.AddRoom("r1", "Plans", false, email)
	require.NoError(t, app.Bridge.RunNow(ctx, bridge.FullArgs{Connection: conn.ID}))
	everything := func(context.Context, habitat_syntax.SpaceURI) (bool, error) { return true, nil }
	listed, _, err := app.BridgeDiscovery.List(
		ctx, group, member, bridge.ListFilter{}, everything, "", 10,
	)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, bridgetest.SourceName, listed[0].Source)
}

package bridge_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	habitat_db "github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
)

const linkCallback = "https://pear.example.com/bridge/link/callback"

// linking is an environment whose host links accounts of the fake source,
// with its flows in a keyval store on the environment's own database.
type linking struct {
	t     *testing.T
	env   *bridgetest.Env
	host  *bridgetest.Host
	oauth *bridgetest.OAuthServer
}

// newFlows returns an encrypted keyval store on env's database, so that
// env.Snapshot sees its rows.
func newFlows(t *testing.T, env *bridgetest.Env) keyval.EncryptedStore {
	t.Helper()
	require.NoError(t, habitat_db.Migrate(t.Context(), env.DB, nil, keyval.Models()))
	kv, err := keyval.New(t.Context(), env.DB)
	require.NoError(t, err)
	flows, err := keyval.NewEncrypted(kv, encrypt.TestKey)
	require.NoError(t, err)
	return flows
}

func linkOptions(t *testing.T, env *bridgetest.Env) bridge.LinkFlowOptions {
	t.Helper()
	return bridge.LinkFlowOptions{Flows: newFlows(t, env), CallbackURL: linkCallback}
}

// newLinking returns an environment whose host runs connector, built over
// the environment's fake OAuth server.
func newLinking(
	t *testing.T, connector func(*bridgetest.OAuthServer) bridge.Connector,
) *linking {
	t.Helper()
	env := bridgetest.NewEnv(t)
	srv := bridgetest.NewOAuthServer(t)
	h := bridgetest.NewHost(t, env, env.Deps, connector(srv))
	h.WithAccountLinking(linkOptions(t, env))
	return &linking{t: t, env: env, host: h, oauth: srv}
}

// newFakeLinking runs the fake connector, whose source signs in through the
// fake OAuth server.
func newFakeLinking(t *testing.T) *linking {
	t.Helper()
	return newLinking(t, func(srv *bridgetest.OAuthServer) bridge.Connector {
		src := bridgetest.NewSource()
		src.SetOAuth(srv)
		return bridgetest.NewFakeConnector(src)
	})
}

// start starts member's link on the environment's connection.
func (l *linking) start(member syntax.DID) string {
	l.t.Helper()
	authURL, err := l.host.StartAccountLink(l.t.Context(), l.env.Group, member, l.env.Conn.ID)
	require.NoError(l.t, err)
	return authURL
}

// signIn starts member's link and signs in to the source as account,
// returning the state and code the callback gets.
func (l *linking) signIn(member syntax.DID, account string) (state, code string) {
	l.t.Helper()
	return l.oauth.SignIn(l.t, l.start(member), account)
}

// link links account to member, start to finish.
func (l *linking) link(member syntax.DID, account string) bridge.LinkRow {
	l.t.Helper()
	state, code := l.signIn(member, account)
	row, err := l.host.CompleteAccountLink(l.t.Context(), state, code)
	require.NoError(l.t, err)
	return row
}

func (l *linking) lookup(account string) (bridge.LinkRow, bool) {
	l.t.Helper()
	row, ok, err := l.env.Links.Lookup(l.t.Context(), l.env.Group,
		accountPrincipal(bridgetest.SourceName, account))
	require.NoError(l.t, err)
	return row, ok
}

func (l *linking) accountLinks(member syntax.DID) []bridge.LinkRow {
	l.t.Helper()
	rows, err := l.host.AccountLinks(l.t.Context(), l.env.Group, member)
	require.NoError(l.t, err)
	return rows
}

func TestAccountLinkRoundTrip(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	clearJobs(t, env, bridge.LinkChangedArgs{}.Kind())

	authURL := l.start(env.Ana.DID)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, l.oauth.URL+"/authorize", u.Scheme+"://"+u.Host+u.Path)
	require.Equal(t, linkCallback, u.Query().Get("redirect_uri"))
	require.Equal(t, "S256", u.Query().Get("code_challenge_method"))

	state, code := l.oauth.SignIn(t, authURL, "7")
	row, err := l.host.CompleteAccountLink(t.Context(), state, code)
	require.NoError(t, err)
	require.Equal(t, accountPrincipal(bridgetest.SourceName, "7"), row.Principal())
	require.Equal(t, env.Ana.DID, row.DID)
	require.Equal(t, bridge.MethodOAuth, row.Method)
	require.Equal(t, l.oauth.URL, row.Issuer, "the issuer is the sign-in page's origin")
	require.WithinDuration(t, l.host.Clock.Now(), row.At, time.Second)

	stored, ok := l.lookup("7")
	require.True(t, ok)
	require.Equal(t, row, stored)
	require.Equal(t, []bridge.LinkRow{row}, l.accountLinks(env.Ana.DID))
	require.Empty(t, l.accountLinks(env.Bo.DID))
	require.Equal(t,
		[]bridge.LinkChangedArgs{{Group: env.Group, Principal: row.Principal()}},
		jobArgs[bridge.LinkChangedArgs](t, env, bridge.LinkChangedArgs{}.Kind()),
		"writing the link is what tells the connectors")
}

func TestAccountLinksListsAccountsOnly(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	require.NoError(t, env.Links.AttestOIDC(t.Context(), env.Group, env.Ana.DID,
		env.Ana.Email, "https://accounts.google.com"))
	row := l.link(env.Ana.DID, "7")
	require.Equal(t, []bridge.LinkRow{row}, l.accountLinks(env.Ana.DID))
}

func TestAccountLinkStateSingleUse(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	state, code := l.signIn(l.env.Ana.DID, "7")
	_, err := l.host.CompleteAccountLink(t.Context(), state, code)
	require.NoError(t, err)
	_, err = l.host.CompleteAccountLink(t.Context(), state, code)
	require.ErrorIs(t, err, bridge.ErrLinkFlowNotFound)
	_, err = l.host.CompleteAccountLink(t.Context(), "made-up", code)
	require.ErrorIs(t, err, bridge.ErrLinkFlowNotFound)
}

func TestAccountLinkExpired(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	state, code := l.signIn(l.env.Ana.DID, "7")
	l.host.Clock.Advance(10*time.Minute + time.Second)
	_, err := l.host.CompleteAccountLink(t.Context(), state, code)
	require.ErrorIs(t, err, bridge.ErrLinkFlowNotFound)
	_, ok := l.lookup("7")
	require.False(t, ok)
}

func TestAccountLinkNonMember(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	_, err := l.host.StartAccountLink(t.Context(), env.Group, env.Dee.DID, env.Conn.ID)
	require.ErrorIs(t, err, bridge.ErrNotMember)

	state, code := l.signIn(env.Ana.DID, "7")
	env.RemoveMember(env.Ana.DID)
	_, err = l.host.CompleteAccountLink(t.Context(), state, code)
	require.ErrorIs(t, err, bridge.ErrNotMember)
	_, ok := l.lookup("7")
	require.False(t, ok, "a member who left meanwhile links nothing")
}

func TestAccountLinkDisabledConnection(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	setEnabled := func(enabled bool) {
		require.NoError(t, env.DB.Model(&bridge.Connection{}).
			Where("id = ?", env.Conn.ID).Update("enabled", enabled).Error)
	}

	setEnabled(false)
	_, err := l.host.StartAccountLink(t.Context(), env.Group, env.Ana.DID, env.Conn.ID)
	require.ErrorIs(t, err, bridge.ErrConnectionDisabled)

	setEnabled(true)
	state, code := l.signIn(env.Ana.DID, "7")
	setEnabled(false)
	_, err = l.host.CompleteAccountLink(t.Context(), state, code)
	require.ErrorIs(t, err, bridge.ErrConnectionDisabled)
	_, ok := l.lookup("7")
	require.False(t, ok)
}

func TestAccountLinkOtherGroupsConnection(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	_, err := l.host.StartAccountLink(t.Context(), "did:plc:othergroup", env.Ana.DID, env.Conn.ID)
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
	_, err = l.host.StartAccountLink(t.Context(), env.Group, env.Ana.DID, "no-such-connection")
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
	err = l.host.UnlinkAccount(t.Context(), "did:plc:othergroup", env.Ana.DID, env.Conn.ID)
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
}

func TestAccountLinkUnsupported(t *testing.T) {
	t.Parallel()
	h := newHarness(t, newAllStub)
	env := h.env
	_, err := h.host.StartAccountLink(t.Context(), env.Group, env.Ana.DID, env.Conn.ID)
	require.ErrorIs(t, err, bridge.ErrLinkingNotSupported, "a host with no flow store")

	h.host.WithAccountLinking(linkOptions(t, env))
	_, err = h.host.StartAccountLink(t.Context(), env.Group, env.Ana.DID, env.Conn.ID)
	require.ErrorIs(t, err, bridge.ErrLinkingNotSupported, "a connector with no AccountLinker")
}

func TestAccountLinkEmptyExternalID(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	state, code := l.signIn(l.env.Ana.DID, "")
	_, err := l.host.CompleteAccountLink(t.Context(), state, code)
	require.ErrorIs(t, err, bridge.ErrLinkFailed)
	require.Empty(t, l.accountLinks(l.env.Ana.DID))
}

func TestAccountLinkBadCode(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	state, _ := l.signIn(l.env.Ana.DID, "7")
	_, err := l.host.CompleteAccountLink(t.Context(), state, "not-the-code")
	require.ErrorIs(t, err, bridge.ErrLinkFailed)
	require.Empty(t, l.accountLinks(l.env.Ana.DID))
}

// TestAccountRelinkMovesSubject pins review focus 2: Bo signing in to the
// account Ana linked moves the link to Bo.
func TestAccountRelinkMovesSubject(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	l.link(env.Ana.DID, "7")
	row := l.link(env.Bo.DID, "7")
	require.Equal(t, env.Bo.DID, row.DID)

	var rows []bridge.LinkRow
	require.NoError(t, env.DB.Where(`"group" = ?`, env.Group).Find(&rows).Error)
	require.Equal(t, []bridge.LinkRow{row}, rows)
	require.Empty(t, l.accountLinks(env.Ana.DID))
}

func TestAccountLinkUpgradesDomainLink(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	p := accountPrincipal(bridgetest.SourceName, "7")
	weak := newLink(env, p, env.Ana.DID)
	weak.Method = bridge.MethodDomain
	require.NoError(t, env.Links.Put(t.Context(), weak))

	row := l.link(env.Ana.DID, "7")
	require.Equal(t, bridge.MethodOAuth, row.Method)
	require.Equal(t, env.Ana.DID, row.DID)
}

func TestUnlinkOwnOnly(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	ctx := t.Context()
	row := l.link(env.Ana.DID, "7")

	err := l.host.UnlinkAccount(ctx, env.Group, env.Bo.DID, env.Conn.ID)
	require.ErrorIs(t, err, bridge.ErrNotLinked)
	got, ok := l.lookup("7")
	require.True(t, ok)
	require.Equal(t, row, got, "Bo's unlink leaves Ana's link")

	require.NoError(t, l.host.UnlinkAccount(ctx, env.Group, env.Ana.DID, env.Conn.ID))
	_, ok = l.lookup("7")
	require.False(t, ok)
	err = l.host.UnlinkAccount(ctx, env.Group, env.Ana.DID, env.Conn.ID)
	require.ErrorIs(t, err, bridge.ErrNotLinked)
}

func TestUnlinkKeepsOtherSources(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	ctx := t.Context()
	require.NoError(t, env.Links.Put(ctx, newLink(env, slackU1, env.Ana.DID)))
	l.link(env.Ana.DID, "7")
	l.link(env.Ana.DID, "8")

	require.NoError(t, l.host.UnlinkAccount(ctx, env.Group, env.Ana.DID, env.Conn.ID))
	rows := l.accountLinks(env.Ana.DID)
	require.Len(t, rows, 1)
	require.Equal(t, slackU1, rows[0].Principal())
}

// TestUnlinkMemberWhoLeft pins that a former member may still take back
// their account, and on a disabled connection.
func TestUnlinkMemberWhoLeft(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	env := l.env
	l.link(env.Ana.DID, "7")
	env.RemoveMember(env.Ana.DID)
	require.NoError(t, env.DB.Model(&bridge.Connection{}).
		Where("id = ?", env.Conn.ID).Update("enabled", false).Error)
	require.NoError(t, l.host.UnlinkAccount(t.Context(), env.Group, env.Ana.DID, env.Conn.ID))
	_, ok := l.lookup("7")
	require.False(t, ok)
}

func TestAccountLinkTokenNotStored(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	countFlows := func() int64 {
		var n int64
		require.NoError(t, l.env.DB.Table("key_values").
			Where("namespace = ?", bridge.LinkFlowsNamespace).Count(&n).Error)
		return n
	}
	state, code := l.signIn(l.env.Ana.DID, "7")
	require.EqualValues(t, 1, countFlows(), "the flow is in its namespace")
	_, err := l.host.CompleteAccountLink(t.Context(), state, code)
	require.NoError(t, err)
	tokens := l.oauth.IssuedTokens()
	require.Len(t, tokens, 1)
	require.Zero(t, countFlows(), "the flow was consumed")
	for table, rows := range l.env.Snapshot() {
		for _, row := range rows {
			for col, v := range row {
				require.NotContains(t, fmt.Sprint(v), tokens[0],
					"%s.%s holds the access token", table, col)
			}
		}
	}
}

// linkingStub is a stub connector that links accounts through the fake
// OAuth server, recording what the host showed it.
type linkingStub struct {
	allStub
	*bridgetest.OAuthServer

	env   bridge.LinkEnv
	creds map[string]string
	err   error
}

func stubOf(s *stub) allStub {
	return allStub{
		baseStub{s},
		accessPart{s},
		crawlPart{s},
		fullPart{s},
		prunePart{s},
		identityPart{s},
	}
}

func (s *linkingStub) LinkOAuth(ctx context.Context, env bridge.LinkEnv) (*oauth2.Config, error) {
	s.env = env
	s.err = env.Credentials(ctx, &s.creds)
	return s.OAuthServer.LinkOAuth(ctx, env)
}

// TestAccountLinkTellsWatchingConnector pins that linking tells a connector
// watching the account, through the observer's job: the flow tells no
// connector itself.
func TestAccountLinkTellsWatchingConnector(t *testing.T) {
	t.Parallel()
	s := &stub{}
	l := newLinking(t, func(srv *bridgetest.OAuthServer) bridge.Connector {
		return &linkingStub{allStub: stubOf(s), OAuthServer: srv}
	})
	env := l.env
	ctx := t.Context()
	p := accountPrincipal(bridgetest.SourceName, "7")
	require.NoError(t, env.Kit().Identity().Watch(ctx, p, "room"))
	clearJobs(t, env, bridge.IdentityArgs{}.Kind())

	l.link(env.Ana.DID, "7")
	require.Zero(t, s.count("identity"), "the flow itself tells no connector")
	require.Empty(t, identityJobs(t, env))
	h := &harness{
		t:     t,
		env:   env,
		stub:  s,
		clock: l.host.Clock,
		queue: l.host.Queue,
		host:  l.host.Host,
	}
	require.NoError(t, h.run(bridge.LinkChangedArgs{Group: env.Group, Principal: p}))
	tellsConnector(t, h, p, bridge.IdentityChange{
		Principal: p, Tags: []string{"room"}, Member: env.Ana.DID, Resolved: true,
	})
}

func TestLinkEnvShowsConnection(t *testing.T) {
	t.Parallel()
	var linker *linkingStub
	l := newLinking(t, func(srv *bridgetest.OAuthServer) bridge.Connector {
		linker = &linkingStub{allStub: stubOf(&stub{}), OAuthServer: srv}
		return linker
	})
	env := l.env
	ctx := t.Context()

	l.start(env.Ana.DID)
	require.ErrorIs(t, linker.err, bridge.ErrNoCredentials)

	conn, err := l.host.CreateConnection(ctx, env.Group, bridgetest.SourceName, "Linked",
		map[string]string{"token": "s3cret"}, map[string]string{"team": "T1"},
		bridge.ConnectionOptions{MirrorPublic: true})
	require.NoError(t, err)
	_, err = l.host.Enable(ctx, conn.ID)
	require.NoError(t, err)
	_, err = l.host.StartAccountLink(ctx, env.Group, env.Ana.DID, conn.ID)
	require.NoError(t, err)
	require.NoError(t, linker.err)
	require.Equal(t, map[string]string{"token": "s3cret"}, linker.creds)
	require.Equal(t, conn.ID, linker.env.Connection)
	require.Equal(t, env.Group, linker.env.Group)
	require.Equal(t, bridgetest.SourceName, linker.env.Source)
	require.True(t, linker.env.Settings.MirrorPublic)
	require.Equal(t, bridge.AccessModeMirror, linker.env.Settings.AccessMode)
	require.JSONEq(t, `{"team":"T1"}`, string(linker.env.Settings.Raw))
}

// countingTransport counts the requests it sends.
type countingTransport struct{ n atomic.Int64 }

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

func TestAccountLinkUsesHTTPClient(t *testing.T) {
	t.Parallel()
	l := newFakeLinking(t)
	transport := &countingTransport{}
	opts := linkOptions(t, l.env)
	opts.HTTPClient = &http.Client{Transport: transport}
	l.host.WithAccountLinking(opts)
	l.link(l.env.Ana.DID, "7")
	require.EqualValues(t, 2, transport.n.Load(), "the token exchange and whoami")
}

func TestLinkStoreDeleteIfSubject(t *testing.T) {
	t.Parallel()
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	require.NoError(t, env.Links.Put(ctx, newLink(env, slackU1, env.Ana.DID)))

	deleted, err := env.Links.DeleteIfSubject(ctx, env.Group, slackU1, env.Bo.DID)
	require.NoError(t, err)
	require.False(t, deleted, "a link to someone else stays")
	_, ok, err := env.Links.Lookup(ctx, env.Group, slackU1)
	require.NoError(t, err)
	require.True(t, ok)

	deleted, err = env.Links.DeleteIfSubject(ctx, env.Group, slackU1, env.Ana.DID)
	require.NoError(t, err)
	require.True(t, deleted)
	_, ok, err = env.Links.Lookup(ctx, env.Group, slackU1)
	require.NoError(t, err)
	require.False(t, ok)

	deleted, err = env.Links.DeleteIfSubject(ctx, env.Group, slackU1, env.Ana.DID)
	require.NoError(t, err)
	require.False(t, deleted, "no link, nothing deleted")
}

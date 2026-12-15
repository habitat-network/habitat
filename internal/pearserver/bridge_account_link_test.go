package pearserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/pearserver"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	"github.com/habitat-network/habitat/internal/utils"
)

// xrpcError is an XRPC error body.
type xrpcError struct {
	Name string `json:"error"`
}

// plainSource is a source whose connector cannot link accounts.
const plainSource = "plain"

// plainConnector is a connector that is not a [bridge.AccountLinker].
type plainConnector struct{}

func (plainConnector) Source() string                  { return plainSource }
func (plainConnector) SpaceTypes() []syntax.NSID       { return nil }
func (plainConnector) MappingVersion() int             { return 1 }
func (plainConnector) SettingsSchema() json.RawMessage { return nil }
func (plainConnector) Validate(context.Context, *bridge.Kit) []bridge.Check {
	return []bridge.Check{{Name: "ok", OK: true}}
}

// linkBed is a test server, authenticated as alice through service auth,
// whose bridge host runs the fake connector, signing in through a fake OAuth
// server, and a connector that cannot link. alice is a member of group,
// which has an enabled connection of each.
type linkBed struct {
	t      *testing.T
	ts     *pearserver_testutil.TestServer
	client *httpx_testutil.TestXRPCClient
	oauth  *bridgetest.OAuthServer
	group  string
	conn   bridge.Connection
	plain  bridge.Connection
}

func newLinkBed(t *testing.T, opts ...utils.Opt[pearserver_testutil.TestServer]) *linkBed {
	t.Helper()
	oauth := bridgetest.NewOAuthServer(t)
	src := bridgetest.NewSource()
	src.SetOAuth(oauth)
	registry := bridge.NewRegistry()
	registry.Register(bridgetest.SourceName, func(bridge.Connection) (bridge.Connector, error) {
		return bridgetest.NewFakeConnector(src), nil
	})
	registry.Register(plainSource, func(bridge.Connection) (bridge.Connector, error) {
		return plainConnector{}, nil
	})
	ts := pearserver_testutil.NewTestServer(t, append([]utils.Opt[pearserver_testutil.TestServer]{
		pearserver_testutil.WithVerifier(
			authn.ValidatorMethodServiceAuth,
			&authntest.Verifier{Caller: authn.Service{DID: alice}},
		),
		pearserver_testutil.WithBridge(registry),
	}, opts...)...)
	b := &linkBed{
		t: t, ts: ts, client: httpx_testutil.NewTestXRPCClient(t), oauth: oauth,
		group: newTestGroup(t, ts, "acme", admin),
	}
	admitToGroup(t, ts, b.group, alice)
	b.conn = b.newConnection(bridgetest.SourceName)
	b.plain = b.newConnection(plainSource)
	return b
}

// newConnection creates and enables a connection of the bed's group.
func (b *linkBed) newConnection(source string) bridge.Connection {
	b.t.Helper()
	ctx := b.t.Context()
	conn, err := b.ts.Bridge.CreateConnection(
		ctx, syntax.DID(b.group), source, source, nil, nil, bridge.ConnectionOptions{},
	)
	require.NoError(b.t, err)
	_, err = b.ts.Bridge.Enable(ctx, conn.ID)
	require.NoError(b.t, err)
	return conn
}

// start calls startAccountLink for conn, returning the status and output.
func (b *linkBed) start(
	conn bridge.ConnectionID,
) (int, habitat.NetworkHabitatBridgeStartAccountLinkOutput) {
	b.t.Helper()
	var out habitat.NetworkHabitatBridgeStartAccountLinkOutput
	code := b.client.Procedure(b.ts.Server.StartAccountLink,
		habitat.NetworkHabitatBridgeStartAccountLinkInput{Group: b.group, Connection: string(conn)},
		&out,
	)
	return code, out
}

// callback plays the source sending the member's browser back to pear.
func (b *linkBed) callback(query url.Values) *httptest.ResponseRecorder {
	b.t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodGet, pearserver.BridgeLinkCallbackPath+"?"+query.Encode(), http.NoBody,
	)
	b.ts.Server.BridgeLinkCallback(rec, req)
	return rec
}

// signIn starts alice's link and signs in to the source as account, and
// returns the callback's answer.
func (b *linkBed) signIn(account string) *httptest.ResponseRecorder {
	b.t.Helper()
	code, out := b.start(b.conn.ID)
	require.Equal(b.t, http.StatusOK, code)
	state, authCode := b.oauth.SignIn(b.t, out.AuthorizationUrl, account)
	return b.callback(url.Values{"state": {state}, "code": {authCode}})
}

var tokenField = regexp.MustCompile(`name="token" value="([^"]+)"`)

// pendingToken returns the token of the confirm page rec answered with.
func (b *linkBed) pendingToken(rec *httptest.ResponseRecorder) string {
	b.t.Helper()
	require.Equal(b.t, http.StatusOK, rec.Code, rec.Body.String())
	m := tokenField.FindStringSubmatch(rec.Body.String())
	require.NotNil(b.t, m, rec.Body.String())
	return m[1]
}

// answer posts the confirm page's form with token and action.
func (b *linkBed) answer(token, action string) *httptest.ResponseRecorder {
	b.t.Helper()
	form := url.Values{"token": {token}, "action": {action}}
	req := httptest.NewRequest(
		http.MethodPost, pearserver.BridgeLinkConfirmPath, strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	b.ts.Server.BridgeLinkConfirm(rec, req)
	return rec
}

// link links account at the fake source to alice, start to confirmation.
func (b *linkBed) link(account string) *httptest.ResponseRecorder {
	b.t.Helper()
	return b.answer(b.pendingToken(b.signIn(account)), "confirm")
}

// requirePageHeaders checks a page is not cached, leaks no referrer and
// cannot be framed.
func requirePageHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Equal(t, "no-referrer", rec.Header().Get("Referrer-Policy"))
	require.Equal(t, "DENY", rec.Header().Get("X-Frame-Options"))
	require.Equal(t, "frame-ancestors 'none'", rec.Header().Get("Content-Security-Policy"))
}

func (b *linkBed) list() (int, habitat.NetworkHabitatBridgeListAccountLinksOutput) {
	b.t.Helper()
	var out habitat.NetworkHabitatBridgeListAccountLinksOutput
	code := b.client.Query(
		b.ts.Server.ListAccountLinks, url.Values{"group": {b.group}}, &out,
	)
	return code, out
}

func (b *linkBed) unlink(conn bridge.ConnectionID) int {
	b.t.Helper()
	var out habitat.NetworkHabitatBridgeUnlinkAccountOutput
	return b.client.Procedure(b.ts.Server.UnlinkAccount,
		habitat.NetworkHabitatBridgeUnlinkAccountInput{Group: b.group, Connection: string(conn)},
		&out,
	)
}

func (b *linkBed) lookup(account string) (bridge.LinkRow, bool) {
	b.t.Helper()
	row, ok, err := b.ts.BridgeLinks.Lookup(b.t.Context(), syntax.DID(b.group), bridge.Principal{
		Kind: bridge.PrincipalAccount, Source: bridgetest.SourceName, Value: account,
	})
	require.NoError(b.t, err)
	return row, ok
}

func TestStartAccountLinkReturnsURL(t *testing.T) {
	b := newLinkBed(t)
	code, out := b.start(b.conn.ID)
	require.Equal(t, http.StatusOK, code)
	u, err := url.Parse(out.AuthorizationUrl)
	require.NoError(t, err)
	require.Equal(t, b.oauth.URL+"/authorize", u.Scheme+"://"+u.Host+u.Path)
	require.Equal(t,
		pearserver_testutil.BridgeLinkCallbackURL, u.Query().Get("redirect_uri"))
	require.NotEmpty(t, u.Query().Get("state"))
}

// Each refusal has its own XRPC error, and a connection of another group is
// as unknown as one that does not exist.
func TestStartAccountLinkErrors(t *testing.T) {
	b := newLinkBed(t)
	other := newTestGroup(t, b.ts, "other", admin)
	foreign, err := b.ts.Bridge.CreateConnection(t.Context(), syntax.DID(other),
		bridgetest.SourceName, "Fake", nil, nil, bridge.ConnectionOptions{})
	require.NoError(t, err)
	// A group has one connection per source: the bed's own, disabled.
	disabled := b.conn
	require.NoError(t, b.ts.DB.Model(&bridge.Connection{}).Where("id = ?", disabled.ID).
		Update("enabled", false).Error)

	for _, tc := range []struct {
		name string
		conn bridge.ConnectionID
		want string
	}{
		{"unknown connection", "nosuchconnection", "ConnectionNotFound"},
		{"another group's connection", foreign.ID, "ConnectionNotFound"},
		{"disabled connection", disabled.ID, "ConnectionDisabled"},
		{"connector cannot link", b.plain.ID, "LinkingNotSupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body xrpcError
			code := b.client.Procedure(b.ts.Server.StartAccountLink,
				habitat.NetworkHabitatBridgeStartAccountLinkInput{
					Group: b.group, Connection: string(tc.conn),
				},
				&body,
			)
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, tc.want, body.Name)
		})
	}

	t.Run("missing connection", func(t *testing.T) {
		code, _ := b.start("")
		require.Equal(t, http.StatusBadRequest, code)
	})
}

// A member whose roles do not grant the method is refused, as is a
// non-member.
func TestStartAccountLinkRequiresMemberMethod(t *testing.T) {
	b := newLinkBed(t)
	_, _, err := b.ts.SpaceStore.PutRecord(t.Context(),
		atgrp.MembersSpace(syntax.DID(b.group)), syntax.DID(b.group),
		atgrp.RoleCollection, atgrp.MemberRole,
		spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{
			DisplayName: "Member", Default: true,
		}),
	)
	require.NoError(t, err)
	code, _ := b.start(b.conn.ID)
	require.Equal(t, http.StatusUnauthorized, code)
	code, _ = b.list()
	require.Equal(t, http.StatusUnauthorized, code)
	require.Equal(t, http.StatusUnauthorized, b.unlink(b.conn.ID))

	stranger := newTestGroup(t, b.ts, "stranger", admin)
	var out habitat.NetworkHabitatBridgeStartAccountLinkOutput
	code = b.client.Procedure(b.ts.Server.StartAccountLink,
		habitat.NetworkHabitatBridgeStartAccountLinkInput{
			Group: stranger, Connection: string(b.conn.ID),
		},
		&out,
	)
	require.Equal(t, http.StatusUnauthorized, code)
}

// The callback links nothing: it asks the person at the browser, naming the
// member and the account, and only their confirmation links.
func TestLinkCallbackCompletes(t *testing.T) {
	b := newLinkBed(t)
	rec := b.signIn("7")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	requirePageHeaders(t, rec)
	page := rec.Body.String()
	require.Contains(t, page, "Fake 7 (7)")
	require.Contains(t, page, "a Habitat member whose name could not be shown ("+alice.String()+")")
	require.Contains(t, page, "If you did not start this from Habitat yourself, cancel.")
	require.NotContains(t, page, "Only continue if you are "+alice.String())
	require.Contains(t, page, `action="`+pearserver.BridgeLinkConfirmPath+`"`)
	_, ok := b.lookup("7")
	require.False(t, ok, "the callback linked before confirmation")

	token := b.pendingToken(rec)
	rec = b.answer(token, "confirm")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	requirePageHeaders(t, rec)
	require.Contains(t, rec.Body.String(), "Linked")
	require.Contains(t, rec.Body.String(), `"habitat-bridge-link"`)
	row, ok := b.lookup("7")
	require.True(t, ok)
	require.Equal(t, alice, row.DID)
	require.Equal(t, bridge.MethodOAuth, row.Method)

	// The token is used once.
	rec = b.answer(token, "confirm")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "expired")
}

func TestLinkConfirmCancel(t *testing.T) {
	b := newLinkBed(t)
	token := b.pendingToken(b.signIn("7"))
	rec := b.answer(token, "cancel")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "Nothing was linked")
	_, ok := b.lookup("7")
	require.False(t, ok)
	// A cancelled token confirms nothing.
	require.Equal(t, http.StatusBadRequest, b.answer(token, "confirm").Code)
	_, ok = b.lookup("7")
	require.False(t, ok)

	rec = b.answer(b.pendingToken(b.signIn("7")), "maybe")
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

// The page names the member by handle, through the hive-first directory,
// and the organization the account is linked into.
func TestLinkCallbackNamesMemberAndGroup(t *testing.T) {
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{DID: alice, Handle: "alice.test"})
	b := newLinkBed(t, pearserver_testutil.WithDirectory(dir))
	group, err := b.ts.Hive.LookupDID(t.Context(), syntax.DID(b.group))
	require.NoError(t, err)

	page := b.signIn("7").Body.String()
	require.Contains(t, page, "the Habitat member @alice.test")
	require.Contains(t, page, "Only continue if you are @alice.test.")
	require.Contains(t, page, "the organization acme (@"+group.Handle.String()+")")
	require.NotContains(t, page, "could not be shown")
}

// The account's name comes from the source, so it is shown as text.
func TestLinkCallbackEscapesAccount(t *testing.T) {
	b := newLinkBed(t)
	rec := b.signIn("<script>alert(1)</script>")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "<script>alert")
	require.Contains(t, rec.Body.String(), "&lt;script&gt;alert(1)&lt;/script&gt;")
}

func TestLinkCallbackExpired(t *testing.T) {
	b := newLinkBed(t)
	code, out := b.start(b.conn.ID)
	require.Equal(t, http.StatusOK, code)
	state, authCode := b.oauth.SignIn(t, out.AuthorizationUrl, "7")
	query := url.Values{"state": {state}, "code": {authCode}}
	require.Equal(t, http.StatusOK, b.callback(query).Code)

	// The state is used once.
	rec := b.callback(query)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "expired")
	requirePageHeaders(t, rec)

	rec = b.callback(url.Values{"state": {"unknown"}, "code": {"c"}})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "expired")

	rec = b.answer("unknown", "confirm")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "expired")
}

func TestLinkCallbackFailures(t *testing.T) {
	b := newLinkBed(t)

	t.Run("the source refused, and its words are escaped", func(t *testing.T) {
		rec := b.callback(url.Values{"error": {"<script>x</script>"}, "state": {"s"}})
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.NotContains(t, rec.Body.String(), "<script>x")
		require.Contains(t, rec.Body.String(), "&lt;script&gt;x")
	})

	t.Run("the source named nobody", func(t *testing.T) {
		rec := b.signIn("")
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "couldn&#39;t tell")
	})

	t.Run("bad code", func(t *testing.T) {
		code, out := b.start(b.conn.ID)
		require.Equal(t, http.StatusOK, code)
		state, _ := b.oauth.SignIn(t, out.AuthorizationUrl, "7")
		rec := b.callback(url.Values{"state": {state}, "code": {"forged"}})
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("the connection was disabled before confirming", func(t *testing.T) {
		token := b.pendingToken(b.signIn("7"))
		require.NoError(t, b.ts.DB.Model(&bridge.Connection{}).
			Where("id = ?", b.conn.ID).Update("enabled", false).Error)
		t.Cleanup(func() {
			require.NoError(t, b.ts.DB.Model(&bridge.Connection{}).
				Where("id = ?", b.conn.ID).Update("enabled", true).Error)
		})
		rec := b.answer(token, "confirm")
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "turned off")
		_, ok := b.lookup("7")
		require.False(t, ok)
	})

	t.Run("an unreadable answer", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, pearserver.BridgeLinkConfirmPath,
			strings.NewReader("%zz"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		b.ts.Server.BridgeLinkConfirm(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

func TestUnlinkAccount(t *testing.T) {
	b := newLinkBed(t)
	require.Equal(t, http.StatusOK, b.link("7").Code)

	require.Equal(t, http.StatusOK, b.unlink(b.conn.ID))
	_, ok := b.lookup("7")
	require.False(t, ok)

	var body xrpcError
	code := b.client.Procedure(b.ts.Server.UnlinkAccount,
		habitat.NetworkHabitatBridgeUnlinkAccountInput{
			Group: b.group, Connection: string(b.conn.ID),
		}, &body)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "NotLinked", body.Name)

	body = xrpcError{}
	code = b.client.Procedure(b.ts.Server.UnlinkAccount,
		habitat.NetworkHabitatBridgeUnlinkAccountInput{
			Group: b.group, Connection: "nosuchconnection",
		}, &body)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "ConnectionNotFound", body.Name)
}

// A member sees only their own account links, and the connection is named
// only when one connection of the group has the link's source.
func TestListAccountLinksOwnOnly(t *testing.T) {
	b := newLinkBed(t)
	ctx := t.Context()
	code, out := b.list()
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, out.Links)

	require.Equal(t, http.StatusOK, b.link("7").Code)
	// bo's link, and alice's email link, are not alice's account links.
	const bo = syntax.DID("did:plc:bo")
	admitToGroup(t, b.ts, b.group, bo)
	require.NoError(t, b.ts.BridgeLinks.Put(ctx, bridge.Link{
		Group: syntax.DID(b.group), Subject: bo, Method: bridge.MethodOAuth, At: time.Now(),
		Principal: bridge.Principal{
			Kind: bridge.PrincipalAccount, Source: bridgetest.SourceName, Value: "8",
		},
	}))
	require.NoError(t, b.ts.BridgeLinks.Put(ctx, bridge.Link{
		Group: syntax.DID(b.group), Subject: alice, Method: bridge.MethodDomain, At: time.Now(),
		Principal: bridge.Principal{Kind: bridge.PrincipalEmail, Value: "alice@acme.test"},
	}))

	code, out = b.list()
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out.Links, 1)
	link := out.Links[0]
	require.Equal(t, bridgetest.SourceName, link.Source)
	require.Equal(t, "7", link.ExternalId)
	require.Equal(t, string(b.conn.ID), link.Connection)
	_, err := syntax.ParseDatetime(link.At)
	require.NoError(t, err)

	// A group has one connection per source; a link of a source it has no
	// connection to names none.
	_, err = b.ts.Bridge.CreateConnection(ctx, syntax.DID(b.group), bridgetest.SourceName,
		"Again", nil, nil, bridge.ConnectionOptions{})
	require.ErrorIs(t, err, bridge.ErrConnectionExists)
	require.NoError(t, b.ts.BridgeLinks.Put(ctx, bridge.Link{
		Group: syntax.DID(b.group), Subject: alice, Method: bridge.MethodOAuth, At: time.Now(),
		Principal: bridge.Principal{Kind: bridge.PrincipalAccount, Source: "slack", Value: "U9"},
	}))
	code, out = b.list()
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out.Links, 2)
	for _, l := range out.Links {
		if l.Source == "slack" {
			require.Empty(t, l.Connection)
		} else {
			require.Equal(t, string(b.conn.ID), l.Connection)
		}
	}
}

// A server without a bridge host serves none of the methods.
func TestAccountLinkWithoutBridge(t *testing.T) {
	ts := newTestServer(t, alice)
	client := httpx_testutil.NewTestXRPCClient(t)
	group := newTestGroup(t, ts, "acme", admin)
	admitToGroup(t, ts, group, alice)
	var out habitat.NetworkHabitatBridgeStartAccountLinkOutput
	code := client.Procedure(ts.Server.StartAccountLink,
		habitat.NetworkHabitatBridgeStartAccountLinkInput{Group: group, Connection: "x"}, &out)
	require.Equal(t, http.StatusNotImplemented, code)

	rec := httptest.NewRecorder()
	ts.Server.BridgeLinkCallback(rec, httptest.NewRequest(
		http.MethodGet, pearserver.BridgeLinkCallbackPath+"?state=s&code=c", http.NoBody))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	rec = httptest.NewRecorder()
	ts.Server.BridgeLinkConfirm(rec, httptest.NewRequest(
		http.MethodPost, pearserver.BridgeLinkConfirmPath, http.NoBody))
	require.Equal(t, http.StatusBadRequest, rec.Code)

	var links habitat.NetworkHabitatBridgeListAccountLinksOutput
	code = client.Query(ts.Server.ListAccountLinks, url.Values{"group": {group}}, &links)
	require.Equal(t, http.StatusNotImplemented, code)
}

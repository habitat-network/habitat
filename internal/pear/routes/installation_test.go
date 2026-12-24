package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/forwarding"
	"github.com/habitat-network/habitat/internal/groupactor"
	habitat_identity "github.com/habitat-network/habitat/internal/identity"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/mcpserver"
	"github.com/habitat-network/habitat/internal/oauthserver"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/pear/routes"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/webui"
)

const (
	installedApp groupactor.ClientID = "https://installed.example.com/client-metadata.json"
	otherApp     groupactor.ClientID = "https://other.example.com/client-metadata.json"

	noteType = syntax.NSID("network.habitat.note")
	leaver   = syntax.DID("did:plc:leaver")
	proxied  = syntax.DID("did:web:proxied.example.com")

	// mintable is a method the group's admin may have service auth signed for.
	mintable = "network.habitat.llm.addConnection"
)

// routeAccess is what a route does with an installed app's token.
type routeAccess int

const (
	// takesNoToken is a route that authenticates nobody by an access token:
	// health, metadata, sign-in pages, the OAuth endpoints, and methods whose
	// request carries its own proof. It is the same for everyone, so it is
	// not called. A route that asks who is calling never belongs here.
	takesNoToken routeAccess = iota
	// refusesInstallation is every other route, until it is made to answer
	// an installation within its slice.
	refusesInstallation
	// allowsInstallation is a route that answers an installation, within its
	// slice.
	allowsInstallation
)

// routeCase is one route and a valid request to it.
type routeCase struct {
	access routeAccess
	// request is what is sent: valid, so that only who asks can refuse it.
	request request
	// normal is a caller the route is for, who gets normalStatus for the same
	// request. They are not set for a route that allows installations.
	normal       authn.Caller
	normalStatus int
	// status is what an allowed installation gets, and removedStatus what it
	// gets once removed.
	status, removedStatus int
}

type request struct {
	method string
	// path is the route's own unless set, for a prefix or a pattern.
	path   string
	query  url.Values
	header http.Header
	body   []byte
}

func get(params ...string) request {
	q := url.Values{}
	for i := 0; i < len(params); i += 2 {
		q.Add(params[i], params[i+1])
	}
	return request{method: http.MethodGet, query: q}
}

func post(body map[string]any) request {
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return request{method: http.MethodPost, body: raw}
}

func (r request) at(path string) request { r.path = path; return r }

func (r request) with(name, value string) request {
	r.header = r.header.Clone()
	if r.header == nil {
		r.header = http.Header{}
	}
	r.header.Set(name, value)
	return r
}

func refused(r request, normal authn.Caller, normalStatus int) routeCase {
	return routeCase{
		access: refusesInstallation, request: r, normal: normal, normalStatus: normalStatus,
	}
}

func allowed(r request) routeCase {
	return routeCase{
		access: allowsInstallation, request: r,
		status: http.StatusOK, removedStatus: http.StatusForbidden,
	}
}

// presents authenticates a request as caller, when it is the kind of caller
// that presents this kind of credential, as a real verifier handles only its
// own.
type presents struct{ caller authn.Caller }

func (p *presents) CanHandle(*http.Request) bool { return p.caller != nil }

func (p *presents) Authenticate(*http.Request) (authn.Caller, error) { return p.caller, nil }

// VerifyToken implements [mcpserver.TokenVerifier].
func (p *presents) VerifyToken(context.Context, string) (authn.Caller, error) {
	if p.caller == nil {
		return nil, authn.ErrInvalidToken
	}
	return p.caller, nil
}

// noMatches is a search index that finds nothing.
type noMatches struct{ search.Index }

func (noMatches) Search(context.Context, search.Query) (search.Result, error) {
	return search.Result{}, nil
}

// pear is every route pear serves, over one group with an app installed.
type pear struct {
	router *mux.Router
	server *httptest.Server

	oauth, serviceAuth, spaceCredential *presents

	group syntax.DID
	// installation may do all an app can in the group's docs spaces, and
	// removed is the same app's earlier installation.
	installation, removed authn.Installation
	// The normal callers: the group's session and its admin.
	session authn.GroupSession
	account authn.Account
	service authn.Service

	// The group's docs spaces. room is only read; scratch and doomed are
	// changed, and relations is a relationspace holding the relation bond.
	room, scratch, doomed, relations habitat_syntax.SpaceURI
	bond                             string
	blob                             string
	// calls counts what reached the service named by proxied.
	calls int
}

func newPear(t *testing.T) *pear {
	t.Helper()
	ctx := t.Context()
	p := &pear{oauth: &presents{}, serviceAuth: &presents{}, spaceCredential: &presents{}}

	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		p.calls++
	}))
	t.Cleanup(upstream.Close)
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: proxied, Handle: "proxied.example.com",
		Services: map[string]identity.ServiceEndpoint{
			"svc": {Type: "Service", URL: upstream.URL},
		},
	})

	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, p.oauth),
		handlers_testutil.WithVerifier(authn.ValidatorMethodServiceAuth, p.serviceAuth),
		handlers_testutil.WithVerifier(authn.ValidatorMethodSpaceCredential, p.spaceCredential),
		handlers_testutil.WithSearchIndex(noMatches{}),
		handlers_testutil.WithDirectory(dir),
	)
	s := ts.Services

	admin := handlers_testutil.Admin
	p.group = syntax.DID(handlers_testutil.NewTestGroup(t, ts, "gardeners", admin))
	handlers_testutil.AdmitToGroup(t, ts, p.group.String(), leaver)
	slice := []string{
		"space:" + handlers_testutil.DocsType.String() + "?collection=*",
		"space:" + handlers_testutil.DocsType.String() +
			"?manage=create&manage=update&manage=delete",
		"credential:slack?action=proxy&action=token&action=verify",
	}
	app, err := s.Groups.Install(ctx, atgrp.InstallInput{
		Group: p.group, ClientID: installedApp, Scopes: slice,
		ApprovedBy: admin, ApprovedAt: time.Now(),
	})
	require.NoError(t, err)
	// The tokens claim everything, so nothing is refused for want of a scope.
	everything := scope.Granted(append([]string{
		"atproto", "rpc:" + mintable + "?aud=*", "space:*?action=read",
		"space:*?collection=*&manage=create&manage=update&manage=delete",
	}, slice...), p.group)
	p.installation = authn.Installation{
		Group: p.group, ID: app.ID, ClientID: app.ClientID, Scopes: everything,
	}
	p.removed = p.installation
	p.removed.ID = "removed"
	p.session = authn.GroupSession{
		Group: p.group, Authorizer: admin, Scopes: everything, ClientID: string(otherApp),
	}
	p.account = authn.Account{DID: admin, Scopes: everything}
	p.service = authn.Service{DID: admin}

	create := func(skey habitat_syntax.SpaceKey, policy string) habitat_syntax.SpaceURI {
		uri, err := ts.SpaceStore.CreateSpace(
			ctx, p.group, handlers_testutil.DocsType, skey, spaces.Policy{Type: policy})
		require.NoError(t, err)
		return uri
	}
	p.room = create("room", spaces.PolicyMemberSpace)
	p.scratch = create("scratch", spaces.PolicyMemberSpace)
	p.doomed = create("doomed", spaces.PolicyMemberSpace)
	p.relations = create("relations", spaces.PolicyRelationSpace)
	require.NoError(t, ts.MemberManager.PutMember(
		ctx, p.scratch, leaver, memberspace.Member{Read: true, Write: true}))
	c, _, err := s.BlobStore.PutBlob(ctx, "text/plain", []byte("hello"))
	require.NoError(t, err)
	p.blob = c.String()
	_, _, err = ts.SpaceStore.PutRecord(ctx, p.room, p.group, noteType, "note",
		spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": noteType.String(), "file": map[string]any{
				"$type": "blob", "ref": map[string]any{"$link": p.blob},
				"mimeType": "text/plain", "size": 5,
			},
		}))
	require.NoError(t, err)
	bond, err := ts.Relations.SetUserRelation(
		ctx, p.relations, leaver, []habitat_syntax.Access{habitat_syntax.AccessRead})
	require.NoError(t, err)
	p.bond = bond.AtSpace().String()

	// What pear serves beyond the handlers.
	const origin = "https://pear.example.com"
	s.Identity, err = habitat_identity.NewServer(
		s.Hive, s.Authenticator, s.PDSForwarding, s.Config.Domain, s.HostKey, dir)
	require.NoError(t, err)
	s.OAuthServer, err = oauthserver.NewOAuthServer(
		encrypt.TestKey, &login.Router{}, dir, s.DB, keyval_testutil.New(t), noop.Meter{},
		origin, oauthserver.NewJWTBearerStore(), s.Groups, s.Provisioner, nil, "",
	)
	require.NoError(t, err)
	s.MCPServer = mcpserver.New(
		p.oauth, s.SpacesStore, s.Enforcer, nil, s.SpaceBlobs, s.HiveDir,
		origin, s.OAuthServer.MCPIssuer(),
	)
	// A dev server, never reached, stands in for the pages' build.
	ui, err := webui.New(webui.Options{
		DevServer: "http://127.0.0.1:1",
		Sessions:  webui.KeyvalSessions(keyval_testutil.New(t), time.Minute),
		Routes:    s.OAuthServer.BrowserRoutes,
	})
	require.NoError(t, err)
	p.router = mux.NewRouter()
	p.router.Use(forwarding.NewServiceProxy(
		s.Authenticator, s.Hive, s.HiveDir, http.DefaultClient))
	routes.Register(p.router, s, ui)
	p.server = httptest.NewServer(p.router)
	t.Cleanup(p.server.Close)
	return p
}

// answer is what a route answered.
type answer struct {
	status int
	body   string
}

func (p *pear) send(t *testing.T, r request, by authn.Caller) answer {
	t.Helper()
	p.oauth.caller, p.serviceAuth.caller, p.spaceCredential.caller = nil, nil, nil
	switch by.(type) {
	case authn.Service:
		p.serviceAuth.caller = by
	case authn.SpaceCredential:
		p.spaceCredential.caller = by
	default:
		p.oauth.caller = by
	}
	req, err := http.NewRequestWithContext(
		t.Context(), r.method, p.server.URL+r.path+"?"+r.query.Encode(), bytes.NewReader(r.body))
	require.NoError(t, err)
	for name, values := range r.header {
		req.Header[name] = values
	}
	req.Header.Set("Authorization", "Bearer token")
	resp, err := p.server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusSwitchingProtocols {
		return answer{status: resp.StatusCode} // the body is an open stream
	}
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return answer{status: resp.StatusCode, body: string(body)}
}

// requireRefused checks an installation is refused for who it is, while a
// caller the route is for gets past authorization with the same request.
func (p *pear) requireRefused(t *testing.T, c routeCase) {
	t.Helper()
	got := p.send(t, c.request, p.installation)
	require.Contains(
		t, []int{http.StatusUnauthorized, http.StatusForbidden}, got.status, got.body)

	require.NotContains(
		t, []int{http.StatusUnauthorized, http.StatusForbidden}, c.normalStatus)
	got = p.send(t, c.request, c.normal)
	require.Equal(t, c.normalStatus, got.status, got.body)
	// How a space a caller may not see is answered.
	require.NotContains(t, got.body, "SpaceNotFound")
}

// routeCases lists every route pear serves by its path. A route that is not
// here fails [TestInstallationRefusedUnlessListed]: decide whether an
// installed app may call it, and refuse it if unsure.
func (p *pear) routeCases() map[string]routeCase {
	const (
		ok         = http.StatusOK
		badRequest = http.StatusBadRequest
		notFound   = http.StatusNotFound
	)
	group, room, scratch := p.group.String(), p.room.String(), p.scratch.String()
	relations := p.relations.String()
	admin := handlers_testutil.Admin.String()
	open := routeCase{access: takesNoToken}
	// A group's methods, which its members call through service auth.
	method := func(r request, normalStatus int) routeCase {
		return refused(r, p.service, normalStatus)
	}
	ofOrg := func(more map[string]any) request {
		body := map[string]any{"org": group, "id": "missing"}
		for k, v := range more {
			body[k] = v
		}
		return post(body)
	}
	note := func(more map[string]any) request {
		body := map[string]any{
			"space": scratch, "repo": group, "collection": noteType, "rkey": "note",
		}
		for k, v := range more {
			body[k] = v
		}
		return post(body)
	}
	record := map[string]any{"$type": noteType, "text": "hi"}
	inRepo := get("space", room, "repo", group)
	// Reading across spaces is about no one space, so a removed app is
	// answered as any caller who may not read: 400 SpaceNotFound.
	acrossSpaces := func(r request, status int) routeCase {
		return routeCase{
			access: allowsInstallation, request: r, status: status, removedStatus: badRequest,
		}
	}

	return map[string]routeCase{
		// Spaces
		// Refused until search is limited to a space of the slice.
		"/xrpc/network.habitat.space.searchRecords": refused(
			get("q", "hello", "space", room), p.session, ok),
		"/xrpc/network.habitat.space.getSnapshot": acrossSpaces(get(), ok),
		"/xrpc/network.habitat.space.subscribe": acrossSpaces(
			get().with("Connection", "Upgrade").with("Upgrade", "websocket").
				with("Sec-WebSocket-Version", "13").
				with("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ=="),
			http.StatusSwitchingProtocols),
		"/xrpc/network.habitat.repo.uploadBlob": refused(
			request{method: http.MethodPost, body: []byte("hello")}, p.session, ok),

		// Profiles
		"/xrpc/network.habitat.actor.getProfiles": refused(get("dids", admin), p.account, ok),

		// Atmosphere Groups
		"/xrpc/org.atgrp.requestJoin": refused(
			post(map[string]any{"group": group, "invite": "unknown"}),
			authn.Service{DID: handlers_testutil.Bob}, badRequest),
		"/xrpc/org.atgrp.leaveGroup": refused(
			post(map[string]any{"group": group}), authn.Service{DID: leaver}, ok),

		// Search configuration
		"/xrpc/network.habitat.search.listCollections": method(get("org", group), ok),
		"/xrpc/network.habitat.search.addCollection": method(
			post(map[string]any{"org": group, "collection": noteType}), ok),
		"/xrpc/network.habitat.search.removeCollection": method(
			post(map[string]any{"org": group, "collection": noteType}), ok),

		// Credentials
		"/xrpc/network.habitat.credential.listProviders":   method(get("org", group), ok),
		"/xrpc/network.habitat.credential.listConnections": method(get("org", group), ok),
		"/xrpc/network.habitat.credential.disconnect":      method(ofOrg(nil), notFound),
		"/xrpc/network.habitat.credential.setShared": method(
			ofOrg(map[string]any{"shared": true}), notFound),
		"/xrpc/network.habitat.credential.listClients":  method(get("org", group), ok),
		"/xrpc/network.habitat.credential.deleteClient": method(ofOrg(nil), notFound),
		"/xrpc/network.habitat.credential.listUsable":   refused(get(), p.session, ok),
		"/xrpc/network.habitat.credential.proxy": refused(post(map[string]any{
			"connection": "missing", "method": "GET", "path": "/",
		}), p.session, badRequest),
		"/xrpc/network.habitat.credential.verifyWebhook": refused(post(map[string]any{
			"connection": "missing", "body": "", "headers": []any{},
		}), p.session, badRequest),

		// MCP gateway
		"/xrpc/network.habitat.mcp.addServer": method(post(map[string]any{
			"org": group, "name": "Tools", "url": "https://tools.example.com/mcp",
			"authType": "manual",
		}), ok),
		"/xrpc/network.habitat.mcp.updateServer":       method(ofOrg(nil), badRequest),
		"/xrpc/network.habitat.mcp.removeServer":       method(ofOrg(nil), badRequest),
		"/xrpc/network.habitat.mcp.listServers":        method(get("org", group), ok),
		"/xrpc/network.habitat.mcp.startAuthorization": method(ofOrg(nil), badRequest),
		"/xrpc/network.habitat.mcp.disconnectServer":   method(ofOrg(nil), badRequest),
		"/xrpc/network.habitat.mcp.search": method(
			ofOrg(map[string]any{"query": "hello"}), ok),
		"/xrpc/network.habitat.mcp.debug": method(
			ofOrg(map[string]any{"method": "tools/list"}), badRequest),
		"/mcp-oauth/callback": open, // a browser's, by its one-time state

		// LLM connections
		"/xrpc/network.habitat.llm.addConnection": method(post(map[string]any{
			"org": group, "name": "Model", "provider": "openai", "model": "gpt", "apiKey": "k",
		}), ok),
		"/xrpc/network.habitat.llm.updateConnection": method(ofOrg(nil), badRequest),
		"/xrpc/network.habitat.llm.removeConnection": method(ofOrg(nil), badRequest),
		"/xrpc/network.habitat.llm.listConnections":  method(get("org", group), ok),
		"/llm/{org}/v1/models": refused(
			get().at("/llm/"+group+"/v1/models"), p.account, ok),
		"/llm/{org}/v1/chat/completions": refused(post(map[string]any{
			"model":    "missing",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}).at("/llm/"+group+"/v1/chat/completions"), p.account, notFound),

		// Relationships
		"/xrpc/network.habitat.relationship.setUserRelation": allowed(post(map[string]any{
			"space": relations, "subject": handlers_testutil.Bob, "access": []string{"read"},
		})),
		"/xrpc/network.habitat.relationship.setSpaceRelation": allowed(post(map[string]any{
			"space": relations, "subject": room, "subjectAccess": "read",
			"access": []string{"read"},
		})),
		"/xrpc/network.habitat.relationship.deleteRelation": allowed(
			post(map[string]any{"uri": p.bond})),
		"/xrpc/network.habitat.relationship.listRelations": allowed(get("space", relations)),
		"/xrpc/network.habitat.relationship.checkUserRelation": allowed(
			get("space", relations, "subject", admin, "access", "read")),
		"/xrpc/network.habitat.relationship.checkSpaceRelation": allowed(get(
			"space", relations, "subject", room, "subjectAccess", "read", "access", "read")),
		"/xrpc/network.habitat.relationship.resolveRelations": allowed(
			get("space", relations, "access", "read")),
		"/xrpc/network.habitat.relationship.listRelatedSpaces": refused(
			get("did", group, "access", "read"), p.session, ok),
		"/xrpc/network.habitat.relationship.resolveSpaces": allowed(get("space", relations)),

		// The permissioned-data proposal's methods
		"/xrpc/com.atproto.space.listSpaces": refused(get(), p.session, ok),
		"/xrpc/com.atproto.space.listWriters": refused( // only for space credentials
			get("space", room), authn.SpaceCredential{Space: p.room}, ok),
		"/xrpc/com.atproto.space.removeWriter": refused(
			post(map[string]any{"space": scratch, "repo": admin}), p.session, ok),
		"/xrpc/com.atproto.space.putRecord": refused(
			note(map[string]any{"record": record}), p.session, ok),
		"/xrpc/com.atproto.space.createRecord": refused(
			note(map[string]any{"record": record, "rkey": "created"}), p.session, ok),
		"/xrpc/com.atproto.space.applyWrites": refused(note(map[string]any{
			"writes": []any{map[string]any{
				"$type":      "com.atproto.space.applyWrites#create",
				"collection": noteType, "rkey": "applied", "value": record,
			}},
		}), p.session, ok),
		"/xrpc/com.atproto.space.getRecord": allowed(get(
			"space", room, "repo", group, "collection", noteType.String(), "rkey", "note")),
		"/xrpc/com.atproto.space.getBlob": allowed(
			get("space", room, "repo", group, "cid", p.blob)),
		"/xrpc/com.atproto.space.listBlobs":       allowed(inRepo),
		"/xrpc/com.atproto.space.listRecords":     allowed(inRepo),
		"/xrpc/com.atproto.space.deleteRecord":    refused(note(nil), p.session, ok),
		"/xrpc/com.atproto.space.listRepoOps":     allowed(inRepo),
		"/xrpc/com.atproto.space.getLatestCommit": allowed(inRepo),
		"/xrpc/com.atproto.space.getRepo":         allowed(inRepo),
		"/xrpc/com.atproto.space.getDelegationToken": refused(
			get("space", room), p.session, ok),
		"/xrpc/com.atproto.space.clearRecords": refused(note(nil), p.session, ok),
		// The archives are refused for what they are once the caller is past.
		"/xrpc/com.atproto.space.importRepo": refused(
			request{method: http.MethodPost, body: []byte("junk")}, p.session, badRequest),
		"/xrpc/com.atproto.space.exportSpaceMeta": refused(get("space", room), p.session, ok),
		"/xrpc/com.atproto.space.importSpaceMeta": refused(
			request{method: http.MethodPost, body: []byte("junk")}, p.session, badRequest),
		"/xrpc/com.atproto.space.authorizeSpaceSync": open, // by its delegation token
		"/xrpc/com.atproto.space.notifyRepoUpdate": refused(post(map[string]any{
			"space": scratch, "repo": leaver, "repoRev": syntax.NewTIDNow(0).String(),
			"data": map[string]any{"$bytes": "aGVsbG8"},
		}), authn.Service{DID: leaver}, ok),
		"/xrpc/com.atproto.space.notifyCredentialsRevoked": refused(
			post(map[string]any{"space": scratch, "credentials": []string{"jti"}}),
			authn.Service{DID: p.group}, ok),
		"/xrpc/com.atproto.repo.uploadBlob": refused(
			request{method: http.MethodPost, body: []byte("hello")}, p.session, ok),
		"/xrpc/com.atproto.server.getSession": refused(get(), p.session, ok),
		"/xrpc/com.atproto.space.createSpace": refused(post(map[string]any{
			"spaceType": handlers_testutil.DocsType, "skey": "created",
			"policy": map[string]any{"$type": spaces.PolicyMemberSpace},
		}), p.session, ok),
		// These ask only ManageSpace, which holds an app to its slice.
		"/xrpc/com.atproto.space.updateSpace": allowed(post(map[string]any{
			"space":  scratch,
			"policy": map[string]any{"$type": spaces.PolicyMemberSpace},
		})),
		"/xrpc/com.atproto.space.getSpace": allowed(get("space", room)),
		"/xrpc/com.atproto.space.deleteSpace": allowed(
			post(map[string]any{"space": p.doomed.String()})),
		"/xrpc/com.atproto.memberspace.putMembers": allowed(post(map[string]any{
			"space":   scratch,
			"members": []any{map[string]any{"did": handlers_testutil.Bob, "read": true}},
		})),
		"/xrpc/com.atproto.memberspace.removeMembers": allowed(post(map[string]any{
			"space": scratch, "dids": []string{handlers_testutil.Bob.String()},
		})),
		"/xrpc/com.atproto.memberspace.listMembers": allowed(get("space", room)),

		// Public pages and documents
		"/health": open,
		"/xrpc/network.habitat.emaildomain.createOrg": open,
		"/client-metadata":                            open,
		"/client-metadata.json":                       open,
		"/.well-known/did.json":                       open,
		"/.well-known/atproto-did":                    open,
		"/.well-known/oauth-authorization-server":     open,
		"/.well-known/oauth-protected-resource":       open,
		oauthserver.MCPMetadataPath:                   open,
		mcpserver.ProtectedResourceMetadataPath + "/": open,
		"/xrpc/com.atproto.identity.resolveDid":       open,
		"/xrpc/com.atproto.identity.resolveHandle":    open,
		"/xrpc/com.atproto.identity.resolveIdentity":  open,
		"/xrpc/": open, // not served: 404

		// Signing in, by the browser's own session, and getting tokens
		"/oauth/authorize":                 open,
		"/oauth-callback":                  open,
		"/oauth/consent":                   open,
		"/oauth/consent/credential":        open,
		"/oauth/credential-callback":       open,
		"/oauth/opensocial":                open,
		"/oauth/create-group":              open,
		oauthserver.MCPAuthorizePath:       open,
		oauthserver.MCPAuthorizeSubmitPath: open,
		oauthserver.MCPAuthorizePagePath:   open,
		"/ui/login/consent":                open,
		"/ui/login/opensocial":             open,
		"/ui/login/create-group":           open,
		"/ui/login/disambiguate":           open,
		"/ui/session/sign-in":              open,
		"/ui/session/sign-out":             open,
		"/ui/connections/connect":          open,
		"/ui/connections/done":             open,
		"/ui/":                             open,
		"/oauth/par":                       open,
		"/oauth/token":                     open,
		"/oauth/forget-login":              open,
		oauthserver.MCPRegisterPath:        open,
		oauthserver.MCPTokenPath:           open,

		// Pear's MCP endpoint
		mcpserver.Path + "/": refused(post(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
				"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
				"clientInfo": map[string]any{"name": "test", "version": "1"},
			},
		}).at(mcpserver.Path+"/"+group).
			with("Content-Type", "application/json").
			with("Accept", "application/json, text/event-stream"), p.account, ok),

		// Forwarded to the caller's PDS, which these tests do not run. Public
		// reads of a named repo go to that repo's PDS, whoever asks.
		"/xrpc/com.atproto.repo.": refused(
			post(nil).at("/xrpc/com.atproto.repo.createRecord"), p.account,
			http.StatusBadGateway),
		"/xrpc/com.atproto.sync.": refused(
			get().at("/xrpc/com.atproto.sync.listRepos"), p.account, http.StatusBadGateway),

		"/xrpc/com.atproto.server.getServiceAuth": refused(
			get("aud", proxied.String()+"#svc", "lxm", mintable),
			p.session, ok),
	}
}

// TestInstallationRefusedUnlessListed walks every route pear serves, so a new
// one fails until someone decides what an installed app may do with it.
func TestInstallationRefusedUnlessListed(t *testing.T) {
	p := newPear(t)
	cases := p.routeCases()

	served := map[string]bool{}
	require.NoError(t, p.router.Walk(func(r *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		path, err := r.GetPathTemplate()
		require.NoError(t, err)
		served[path] = true
		return nil
	}))
	var unlisted, gone []string
	for path := range served {
		if _, ok := cases[path]; !ok {
			unlisted = append(unlisted, path)
		}
	}
	for path := range cases {
		if !served[path] {
			gone = append(gone, path)
		}
	}
	slices.Sort(unlisted)
	require.Empty(t, unlisted, "decide whether an installed app may call these routes")
	require.Empty(t, gone, "these routes are listed but not served")

	for path, c := range cases {
		if c.access == takesNoToken {
			continue
		}
		if c.request.path == "" {
			c.request.path = path
		}
		t.Run(strings.Trim(path, "/"), func(t *testing.T) {
			// The request must reach the route it is listed for.
			var match mux.RouteMatch
			require.True(t, p.router.Match(
				httptest.NewRequest(c.request.method, c.request.path, http.NoBody), &match))
			reached, err := match.Route.GetPathTemplate()
			require.NoError(t, err)
			require.Equal(t, path, reached)

			if c.access == refusesInstallation {
				p.requireRefused(t, c)
				return
			}
			got := p.send(t, c.request, p.removed)
			require.Equal(t, c.removedStatus, got.status, got.body)
			if got.status == http.StatusBadRequest {
				require.Contains(t, got.body, "SpaceNotFound", "refused, not malformed")
			}
			got = p.send(t, c.request, p.installation)
			require.Equal(t, c.status, got.status, got.body)
		})
	}
}

// TestInstallationIsNotProxied: a call with Atproto-Proxy is signed as the
// group and leaves pear, whatever its method, before any route sees it.
func TestInstallationIsNotProxied(t *testing.T) {
	p := newPear(t)
	for _, method := range []string{
		mintable,                              // one the group's admin may call
		"com.atproto.space.getRecord",         // one an installation may call here
		"network.habitat.space.searchRecords", // one refused here
	} {
		call := post(nil).at("/xrpc/"+method).with("Atproto-Proxy", proxied.String()+"#svc")
		got := p.send(t, call, p.installation)
		require.Equal(t, http.StatusUnauthorized, got.status, got.body)
		require.Zero(t, p.calls, "nothing reaches the service")
	}
	call := post(nil).at("/xrpc/"+mintable).
		with("Atproto-Proxy", proxied.String()+"#svc")
	got := p.send(t, call, p.session)
	require.Equal(t, http.StatusOK, got.status, got.body)
	require.Equal(t, 1, p.calls)
}

package authorize

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/scope"
)

// registerApp registers f.app with pear as "Claude", which anyone can do, and
// returns a flow of it that asks for no scopes.
func (f browserFixture) registerApp(t *testing.T) pkceFlow {
	t.Helper()
	res, err := f.srv.Client().Post(
		f.srv.URL+oauthserver.MCPRegisterPath, "application/json",
		strings.NewReader(`{"client_name":"Claude","redirect_uris":["`+f.app.redirectURI()+`"]}`),
	)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusCreated, res.StatusCode)
	var out struct {
		ClientID string `json:"client_id"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
	flow := f.newFlow("client-state")
	flow.config.ClientID = out.ClientID
	flow.config.Scopes = nil
	return flow
}

// atMCPDoor is flow started at the MCP authorize endpoint.
func (f browserFixture) atMCPDoor(flow pkceFlow) pkceFlow {
	config := *flow.config
	config.Endpoint.AuthURL = f.srv.URL + oauthserver.MCPAuthorizePath
	flow.config = &config
	return flow
}

// signInAtMCPDoor starts flow at the MCP door in b and enters testPerson's
// handle. It returns the request's key, and the URL of their provider.
func (f browserFixture) signInAtMCPDoor(
	t *testing.T, b *testBrowser, flow pkceFlow,
) (request, provider string) {
	t.Helper()
	page := b.get(unpushedURL(t, f.atMCPDoor(flow), nil))
	require.Equal(t, accountPath, page.url.Path, page.body)
	request = requestOf(t, page.url)
	res := b.inertiaPost(accountPath, url.Values{
		"request": {request}, "handle": {testPerson},
	})
	require.Equal(t, http.StatusConflict, res.status, res.body)
	return request, res.header.Get("X-Inertia-Location")
}

// Anyone can register a client under any name, and send someone a link that
// signs them in to it. Asking for no scopes must not get it a code before the
// person has seen who is asking and where the answer goes.
func TestSignInWithoutScopesNeedsConsent(t *testing.T) {
	for name, open := range map[string]func(
		t *testing.T, f browserFixture, b *testBrowser, flow pkceFlow,
	) landing{
		"link": func(t *testing.T, f browserFixture, b *testBrowser, flow pkceFlow) landing {
			return b.get(unpushedURL(t, flow, url.Values{"scope": {""}}))
		},
		"link, already signed in": func(
			t *testing.T, f browserFixture, b *testBrowser, flow pkceFlow,
		) landing {
			first := b.get(f.par(t, f.newFlow("another-state")))
			require.Equal(t, consentPath, first.url.Path, first.body)
			approveRequest(t, b, requestOf(t, first.url))
			return b.get(unpushedURL(t, flow, nil))
		},
		"MCP door": func(t *testing.T, f browserFixture, b *testBrowser, flow pkceFlow) landing {
			_, provider := f.signInAtMCPDoor(t, b, flow)
			return b.get(provider)
		},
		"group": func(t *testing.T, f browserFixture, b *testBrowser, flow pkceFlow) landing {
			page := b.get(unpushedURL(t, flow, url.Values{"login_hint": {testGroup.String()}}))
			require.Equal(t, memberPath, page.url.Path, page.body)
			res := b.inertiaPost(memberPath, url.Values{
				"request": {requestOf(t, page.url)}, "handle": {"admin.example.com"},
			})
			require.Equal(t, http.StatusConflict, res.status, res.body)
			return b.get(res.header.Get("X-Inertia-Location"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			setup := func(t *testing.T) (browserFixture, *testBrowser, pkceFlow, landing) {
				t.Helper()
				f := newBrowserFixtureWith(t, pearSetup{
					groups: fakeGroups{member: testCreator},
				})
				b, flow := newTestBrowser(t, f.srv), f.registerApp(t)
				consent := open(t, f, b, flow)
				require.Empty(t, f.app.callbacks, "no answer before consent")
				require.Equal(t, consentPath, consent.url.Path, consent.body)
				return f, b, flow, consent
			}

			t.Run("approve", func(t *testing.T) {
				f, b, flow, consent := setup(t)
				b.visit(consent.url.String()).
					AssertInertia("authorize/consent").
					AssertProp("clientName", "Claude").
					AssertProp("redirectTarget", "127.0.0.1").
					AssertProp("scopes", []string{})

				answer := approveRequest(t, b, requestOf(t, consent.url)).Query()
				require.Equal(t, flow.state, answer.Get("state"))
				tok := f.exchange(t, flow, answer.Get("code"))
				require.NotEmpty(t, tok.AccessToken)
				granted, _ := tok.Extra("scope").(string)
				require.Empty(t, granted)
			})

			t.Run("deny", func(t *testing.T) {
				f, b, flow, consent := setup(t)
				request := requestOf(t, consent.url)
				res := b.inertiaPostJSON(denyPath, map[string]any{"request": request})
				require.Equal(t, http.StatusConflict, res.status, res.body)
				loc, err := url.Parse(res.header.Get("X-Inertia-Location"))
				require.NoError(t, err)
				require.Equal(t, f.app.redirectURI(), loc.Scheme+"://"+loc.Host+loc.Path)
				require.Equal(t, "access_denied", loc.Query().Get("error"))
				require.Equal(t, f.o.MCPIssuer(), loc.Query().Get("iss"))
				require.Equal(t, flow.state, loc.Query().Get("state"))
				require.Empty(t, loc.Query().Get("code"))

				after := b.inertiaPostJSON(consentPath, map[string]any{"request": request})
				require.Equal(t, http.StatusBadRequest, after.status, "a denied request is over")
			})
		})
	}
}

// Nor can an attacker go through the account page for the person, and send them
// the request.
func TestRequestStoredByAnotherBrowserIsRefused(t *testing.T) {
	f := newBrowserFixture(t)
	flow := f.registerApp(t)
	request, _ := f.signInAtMCPDoor(t, newTestBrowser(t, f.srv), flow)
	b := newTestBrowser(t, f.srv)

	requireError(b, "/oauth/authorize?"+url.Values{
		"request_uri": {request}, "client_id": {flow.config.ClientID},
	}.Encode(), http.StatusBadRequest, msgRequestExpired)

	requireError(b, pagePath(resumePath, request), http.StatusBadRequest, msgRequestExpired)
	require.Empty(t, f.app.callbacks)
}

// Both doors' metadata says every answer names its issuer (RFC 9207).
func TestErrorRedirectsNameTheIssuer(t *testing.T) {
	f := newBrowserFixture(t)
	document, registered := f.newFlow("client-state"), f.atMCPDoor(f.registerApp(t))

	t.Run("denial of a client with a document", func(t *testing.T) {
		b := newTestBrowser(t, f.srv)
		consent := b.get(f.par(t, document))
		require.Equal(t, consentPath, consent.url.Path, consent.body)
		b.post(denyPath, url.Values{"request": {requestOf(t, consent.url)}})
		require.Len(t, f.app.callbacks, 1)
		require.Equal(t, "access_denied", f.app.callbacks[0].Get("error"))
		require.Equal(t, []string{f.o.issuer}, f.app.callbacks[0]["iss"])
	})

	for name, tt := range map[string]struct {
		flow   pkceFlow
		issuer string
	}{
		"invalid scope at the atproto door": {document, f.o.issuer},
		"invalid scope at the MCP door":     {registered, f.o.MCPIssuer()},
	} {
		t.Run(name, func(t *testing.T) {
			f.app.callbacks = nil
			newTestBrowser(t, f.srv).get(
				unpushedURL(t, tt.flow, url.Values{"scope": {"transition:generic"}}),
			)
			require.Len(t, f.app.callbacks, 1)
			require.Equal(t, "invalid_scope", f.app.callbacks[0].Get("error"))
			require.Equal(t, []string{tt.issuer}, f.app.callbacks[0]["iss"])
		})
	}
}

func TestDenyRefusesRequestBoundToAnotherSession(t *testing.T) {
	f := newBrowserFixture(t)
	owner := newTestBrowser(t, f.srv)
	consent := owner.get(f.par(t, f.newFlow("client-state")))
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	request := requestOf(t, consent.url)

	other := newTestBrowser(t, f.srv).post(denyPath, url.Values{"request": {request}})
	require.Equal(t, http.StatusBadRequest, other.status)
	require.Empty(t, f.app.callbacks)

	require.NotEmpty(t, approveRequest(t, owner, request).Query().Get("code"))
}

// A registered client's token works at /mcp whatever its scopes, so consent
// says so.
func TestConsentDescribesToolsToRegisteredClients(t *testing.T) {
	f := newBrowserFixture(t)
	registered := f.registerApp(t)
	document := f.newFlow("client-state")
	tools := scope.Description{Scope: scope.MCP, Resource: "mcp"}
	signsIn := scope.Description{Scope: "atproto", Resource: "atproto"}

	for name, tt := range map[string]struct {
		flow      pkceFlow
		scopes    []string
		described []scope.Description
	}{
		"registered, no scopes": {registered, []string{}, []scope.Description{tools}},
		"registered, mcp":       {registered, []string{"mcp"}, []scope.Description{tools}},
		"document, no scopes":   {document, []string{}, []scope.Description{}},
		"document, atproto":     {document, []string{"atproto"}, []scope.Description{signsIn}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newTestBrowser(t, f.srv)
			consent := b.get(unpushedURL(t, tt.flow, url.Values{
				"scope": {strings.Join(tt.scopes, " ")},
			}))
			require.Equal(t, consentPath, consent.url.Path, consent.body)
			b.visit(consent.url.String()).
				AssertProp("clientId", tt.flow.config.ClientID).
				AssertProp("scopes", tt.scopes).
				AssertProp("described", tt.described)
		})
	}
}

package forwarding

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/stretchr/testify/require"
)

// authenticatesAs authenticates every request as the account did.
func authenticatesAs(did syntax.DID) *authn.Authenticator {
	return authntest.AuthenticatesAs(authn.Account{DID: did})
}

func newTestServiceProxyHive(t *testing.T) hive.Hive {
	t.Helper()
	h, err := hive.NewHive("example.com", "pear.example.com", pear_testutil.NewPearDB(t))
	require.NoError(t, err)
	return h
}

// neverNext is a handler that fails the test if called.
func neverNext(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next handler should not have been called")
	})
}

func TestServiceProxyNoHeader_CallsNext(t *testing.T) {
	sp := NewServiceProxy(
		authntest.Refuses(),
		nil,
		identity.NewMockDirectory(),
		httpx.NewClient(),
	)

	nextCalled := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
	sp(next).ServeHTTP(w, r)

	require.True(t, nextCalled)
	require.Equal(t, http.StatusOK, w.Code)
}

func TestServiceProxyMalformedHeader_Returns400(t *testing.T) {
	sp := NewServiceProxy(
		authenticatesAs(syntax.DID("did:web:alice.org.example.com")),
		nil,
		identity.NewMockDirectory(),
		httpx.NewClient(),
	)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
	r.Header.Set("Atproto-Proxy", "did:web:labeler.example.com") // missing #serviceId
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusBadRequest, w.Code)

	for name, header := range map[string]string{
		"empty did":        "#atproto_labeler",
		"empty service id": "did:web:labeler.example.com#",
		"second hash":      "did:web:labeler.example.com#a#b",
		"space":            "did:web:labeler.example.com#atproto labeler",
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
			r.Header.Set("Atproto-Proxy", header)
			sp(neverNext(t)).ServeHTTP(w, r)

			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Contains(t, w.Body.String(), "InvalidRequest")
		})
	}
}

func TestServiceProxy_ProtectedMethod_Returns400(t *testing.T) {
	sp := NewServiceProxy(
		authenticatesAs(syntax.DID("did:web:alice.org.example.com")),
		nil,
		identity.NewMockDirectory(),
		httpx.NewClient(),
	)

	for _, method := range []string{
		"com.atproto.server.getSession",
		"com.atproto.admin.getAccountInfo",
	} {
		t.Run(method, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/xrpc/"+method, http.NoBody)
			r.Header.Set("Atproto-Proxy", "did:web:labeler.example.com#atproto_labeler")
			sp(neverNext(t)).ServeHTTP(w, r)

			require.Equal(t, http.StatusBadRequest, w.Code)
			var body map[string]string
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, "InvalidToken", body["error"])
			require.Equal(t, "Bad token method", body["message"])
		})
	}
}

// proxyTo runs one request through a serviceProxy whose target is upstream,
// and returns the response seen by the caller.
func proxyTo(
	t *testing.T,
	upstream http.HandlerFunc,
	req func(r *http.Request),
	method string,
	nsid string,
) *httptest.ResponseRecorder {
	t.Helper()
	h := newTestServiceProxyHive(t)
	callerID, err := h.MintIdentity(context.Background(), "alice", "org")
	require.NoError(t, err)

	target := httptest.NewServer(upstream)
	t.Cleanup(target.Close)

	const targetDID = "did:web:host.test"
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:      syntax.DID(targetDID),
		Services: map[string]identity.ServiceEndpoint{"svc": {URL: target.URL}},
	})
	sp := NewServiceProxy(authenticatesAs(callerID.DID), h, dir, httpx.NewClient())

	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/xrpc/"+nsid, strings.NewReader(`{}`))
	r.Header.Set("Atproto-Proxy", targetDID+"#svc")
	req(r)
	sp(neverNext(t)).ServeHTTP(w, r)
	return w
}

func TestServiceProxy_TokenAudienceIncludesService(t *testing.T) {
	var token string
	w := proxyTo(t, func(w http.ResponseWriter, r *http.Request) {
		token = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}, func(*http.Request) {}, http.MethodGet, "app.bsky.feed.getTimeline")
	require.Equal(t, http.StatusOK, w.Code)

	claims := &jwt.MapClaims{}
	_, _, err := jwt.NewParser(jwt.WithoutClaimsValidation()).ParseUnverified(token, claims)
	require.NoError(t, err)
	aud, err := claims.GetAudience()
	require.NoError(t, err)
	require.Equal(t, jwt.ClaimStrings{"did:web:host.test#svc"}, aud)
	require.Equal(t, "app.bsky.feed.getTimeline", (*claims)["lxm"])
	exp, err := claims.GetExpirationTime()
	require.NoError(t, err)
	iat, err := claims.GetIssuedAt()
	require.NoError(t, err)
	require.LessOrEqual(t, exp.Sub(iat.Time), 60*time.Second)
}

func TestServiceProxy_SendsOnlyAllowedRequestHeaders(t *testing.T) {
	var got http.Header
	w := proxyTo(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
	}, func(r *http.Request) {
		r.Header.Set("Cookie", "session=secret")
		r.Header.Set("X-Custom", "nope")
		r.Header.Set("Accept-Language", "en")
		r.Header.Set("X-Atproto-Foo", "bar")
		r.Header.Set("Content-Type", "application/json")
	}, http.MethodPost, "app.bsky.feed.sendThing")
	require.Equal(t, http.StatusOK, w.Code)

	require.Empty(t, got.Get("Cookie"))
	require.Empty(t, got.Get("X-Custom"))
	require.Equal(t, "en", got.Get("Accept-Language"))
	require.Equal(t, "bar", got.Get("X-Atproto-Foo"))
	require.Equal(t, "application/json", got.Get("Content-Type"))
	require.Equal(t, "identity", got.Get("Accept-Encoding"))
}

func TestServiceProxy_PassesBackOnlyAllowedHeaders(t *testing.T) {
	w := proxyTo(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "5")
		w.Header().Set("Atproto-Repo-Rev", "rev1")
		w.Header().Set("Set-Cookie", "a=b")
		w.Header().Set("X-Custom", "nope")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}, func(*http.Request) {}, http.MethodGet, "app.bsky.feed.getTimeline")

	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "application/json", w.Header().Get("Content-Type"))
	require.Equal(t, "5", w.Header().Get("Retry-After"))
	require.Equal(t, "rev1", w.Header().Get("Atproto-Repo-Rev"))
	require.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	require.Equal(t, "default-src 'none'; sandbox", w.Header().Get("Content-Security-Policy"))
	require.Empty(t, w.Header().Get("Set-Cookie"))
	require.Empty(t, w.Header().Get("X-Custom"))
	require.JSONEq(t, `{"ok":true}`, w.Body.String())
}

func TestServiceProxy_UpstreamFailureIsRebuilt(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		status  int
		body    string
	}{
		{
			name: "json error is kept and WWW-Authenticate dropped",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"BadJwtAudience","message":"m"}`))
			},
			status: http.StatusUnauthorized,
			body:   `{"error":"BadJwtAudience","message":"m"}`,
		},
		{
			name: "non-json body takes the status name",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("WWW-Authenticate", "Bearer")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("nope"))
			},
			status: http.StatusUnauthorized,
			body:   `{"error":"AuthenticationRequired","message":"AuthenticationRequired"}`,
		},
		{
			name: "500 becomes 502",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			status: http.StatusBadGateway,
			body:   `{"error":"InternalServerError","message":"InternalServerError"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := proxyTo(t, tt.handler, func(*http.Request) {}, http.MethodGet,
				"app.bsky.feed.getTimeline")
			require.Equal(t, tt.status, w.Code)
			require.JSONEq(t, tt.body, w.Body.String())
			require.Empty(t, w.Header().Get("WWW-Authenticate"))
		})
	}
}

func TestServiceProxyAuthFails_Returns401(t *testing.T) {
	sp := NewServiceProxy(
		authntest.Refuses(),
		nil,
		identity.NewMockDirectory(),
		httpx.NewClient(),
	)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
	r.Header.Set("Atproto-Proxy", "did:web:labeler.example.com#atproto_labeler")
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusUnauthorized, w.Code)
	// The challenge is what makes an OAuth client refresh its token.
	require.Equal(t, `Bearer error="invalid_token"`, w.Header().Get("WWW-Authenticate"))
}

// Only an OAuth session may have pear sign service auth for it: a request
// with no credential the OAuth server takes is unauthenticated.
func TestServiceProxyNoCredential_Returns401(t *testing.T) {
	sp := NewServiceProxy(
		authn.NewAuthenticator(nil, nil, nil, nil),
		nil,
		identity.NewMockDirectory(),
		httpx.NewClient(),
	)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
	r.Header.Set("Atproto-Proxy", "did:web:labeler.example.com#atproto_labeler")
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Empty(t, w.Header().Get("WWW-Authenticate"))
}

func TestServiceProxyDIDResolutionFails_Returns502(t *testing.T) {
	// Empty directory — LookupDID will not find the target DID.
	sp := NewServiceProxy(
		authenticatesAs(syntax.DID("did:web:alice.org.example.com")),
		nil,
		identity.NewMockDirectory(),
		httpx.NewClient(),
	)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
	r.Header.Set("Atproto-Proxy", "did:web:labeler.example.com#atproto_labeler")
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusBadGateway, w.Code)
}

func TestServiceProxyServiceNotFound_Returns400(t *testing.T) {
	const targetDID = "did:web:labeler.example.com"
	dir := identity.NewMockDirectory()
	// DID is registered but does not have the requested service.
	dir.Insert(identity.Identity{
		DID: syntax.DID(targetDID),
		Services: map[string]identity.ServiceEndpoint{
			"other_service": {URL: "https://other.example.com"},
		},
	})
	sp := NewServiceProxy(
		authenticatesAs(syntax.DID("did:web:alice.org.example.com")),
		nil,
		dir,
		httpx.NewClient(),
	)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
	r.Header.Set("Atproto-Proxy", targetDID+"#atproto_labeler")
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusBadRequest, w.Code)
}

// TestServiceProxyIntegration_ForwardsWithServiceAuth verifies the full proxy flow:
// the middleware resolves the target DID, signs a service auth JWT on the caller's
// behalf, and forwards the request stripping DPoP and Atproto-Proxy headers.
func TestServiceProxyIntegration_ForwardsWithServiceAuth(t *testing.T) {
	h := newTestServiceProxyHive(t)
	callerID, err := h.MintIdentity(context.Background(), "alice", "org")
	require.NoError(t, err)

	// Record the forwarded request for assertions.
	var received *http.Request
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Clone(context.Background())
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	const targetDID = "did:web:labeler.example.com"
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:      syntax.DID(targetDID),
		Services: map[string]identity.ServiceEndpoint{"atproto_labeler": {URL: target.URL}},
	})

	sp := NewServiceProxy(authenticatesAs(callerID.DID), h, dir, httpx.NewClient())

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
	r.Header.Set("Atproto-Proxy", targetDID+"#atproto_labeler")
	r.Header.Set("DPoP", "some-dpop-proof")
	r.Header.Set("Habitat-Auth-Method", "oauth")
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusOK, w.Code)
	require.NotNil(t, received, "forwarded request was not received by target")
	require.Empty(
		t,
		received.Header.Get("Atproto-Proxy"),
		"Atproto-Proxy must be stripped to prevent forwarding loops",
	)
	require.Empty(
		t,
		received.Header.Get("DPoP"),
		"DPoP must be stripped (proof is bound to Habitat's endpoint)",
	)
	require.Empty(
		t,
		received.Header.Get("Habitat-Auth-Method"),
		"Habitat-Auth-Method must be stripped, or the target's OAuthServer.CanHandle "+
			"would misidentify the forwarded service-auth JWT as an OAuth token",
	)

	// Verify the forwarded Authorization is a service auth JWT issued by the caller.
	auth := received.Header.Get("Authorization")
	require.True(t, strings.HasPrefix(auth, "Bearer "), "Authorization must be a Bearer token")
	token := strings.TrimPrefix(auth, "Bearer ")
	p := jwt.NewParser(jwt.WithoutClaimsValidation())
	claims := &jwt.MapClaims{}
	_, _, err = p.ParseUnverified(token, claims)
	require.NoError(t, err)
	iss, err := claims.GetIssuer()
	require.NoError(t, err)
	require.Equal(t, callerID.DID.String(), iss)
	aud, err := claims.GetAudience()
	require.NoError(t, err)
	require.NotEmpty(t, aud)
	require.Contains(t, aud[0], targetDID)
}

// TestServiceProxyIntegration_DoesNotDuplicateCORSHeaders covers a real
// failure mode when the proxy target is this same pear instance (any
// did:web:*.pear.local... org): the target's own response already carries
// Access-Control-*/Vary headers set by the same global CORS middleware the
// outer request passed through, so blindly forwarding them would duplicate
// each header on the final response. Browsers treat a duplicated
// Access-Control-Allow-Origin as an invalid CORS response and fail the
// request outright, so the proxy must drop these from the forwarded
// response and let the outer middleware's own headers stand.
func TestServiceProxyIntegration_DoesNotDuplicateCORSHeaders(t *testing.T) {
	h := newTestServiceProxyHive(t)
	callerID, err := h.MintIdentity(context.Background(), "alice", "org")
	require.NoError(t, err)

	// The target simulates another route on this same server, which the
	// outer CORS middleware would have already run for.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Vary", "Origin")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	const targetDID = "did:web:org.pear.local.habitat.network"
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:      syntax.DID(targetDID),
		Services: map[string]identity.ServiceEndpoint{"atgrp": {URL: target.URL}},
	})

	sp := NewServiceProxy(authenticatesAs(callerID.DID), h, dir, httpx.NewClient())

	w := httptest.NewRecorder()
	r := httptest.NewRequest(
		http.MethodGet,
		"/xrpc/community.opensocial.updatePermissions",
		http.NoBody,
	)
	r.Header.Set("Atproto-Proxy", targetDID+"#atgrp")
	// Simulate the outer CORS middleware having already set these headers
	// on the same ResponseWriter before this middleware runs.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Vary", "Origin")
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, []string{"*"}, w.Header().Values("Access-Control-Allow-Origin"))
	require.Equal(t, []string{"Origin"}, w.Header().Values("Vary"))
}

func TestServiceProxyNotHostedCaller_Returns403(t *testing.T) {
	h := newTestServiceProxyHive(t)
	targetDID := "did:web:labeler.example.com"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("a call for an account pear doesn't host must not be forwarded")
	}))
	t.Cleanup(target.Close)

	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:      syntax.DID(targetDID),
		Services: map[string]identity.ServiceEndpoint{"atproto_labeler": {URL: target.URL}},
	})

	sp := NewServiceProxy(authenticatesAs("did:plc:12345"), h, dir, httpx.NewClient())

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
	r.Header.Set("Atproto-Proxy", targetDID+"#atproto_labeler")
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusForbidden, w.Code)
	var body struct{ Error, Message string }
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	require.Equal(t, "AccountNotHosted", body.Error)
	require.Contains(t, body.Message, "did:plc:12345")
}

// An app whose session lacks the scope for a method is told so by name, as a
// reference PDS tells it, so that it can ask its user to sign in again.
func TestServiceProxyNamesAMissingScope(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a refused call must not be forwarded")
	}))
	t.Cleanup(target.Close)
	const targetDID = "did:web:host.example.com"
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:      targetDID,
		Services: map[string]identity.ServiceEndpoint{"atgrp": {URL: target.URL}},
	})
	const alice = syntax.DID("did:plc:alice")
	sp := NewServiceProxy(
		authntest.AuthenticatesAsScoped(authn.Account{
			DID: alice, Scopes: scope.Granted([]string{"atproto"}, alice),
		}),
		newTestServiceProxyHive(t), dir, httpx.NewClient(),
	)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(
		http.MethodGet, "/xrpc/network.habitat.mcp.listServers", http.NoBody,
	)
	r.Header.Set("Atproto-Proxy", targetDID+"#atgrp")
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	var body struct{ Error string }
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	require.Equal(t, "ScopeMissingError", body.Error)
}

// Pear signs as a group only for a session one of its current members
// authorized, and only for a method the session holds: not for the group's
// own account, and not once the member who authorized the session has left.
func TestServiceProxyRefusesToSignAsAGroupWithoutAMember(t *testing.T) {
	h := newTestServiceProxyHive(t)
	const group, alice, former = syntax.DID("did:web:acme.example.com"),
		syntax.DID("did:plc:alice"), syntax.DID("did:plc:former")
	targetDID := "did:web:host.example.com"
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("a refused call must not be forwarded")
	}))
	t.Cleanup(target.Close)
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:      syntax.DID(targetDID),
		Services: map[string]identity.ServiceEndpoint{"atgrp": {URL: target.URL}},
	})
	acme := authntest.Group{DID: group, Members: []syntax.DID{alice}}
	const method = "network.habitat.relationship.listRelations"
	holds := scope.Granted([]string{"rpc:" + method + "?aud=*"}, group)
	other := scope.Granted([]string{"rpc:network.habitat.mcp.listServers?aud=*"}, group)

	for name, caller := range map[string]authn.Caller{
		"the group's own account": authn.Account{DID: group, Scopes: holds},
		"a former member's session": authn.GroupSession{
			Group: group, Authorizer: former, Scopes: holds,
		},
		"a session naming no member": authn.GroupSession{Group: group, Scopes: holds},
		"a session the group started": authn.GroupSession{
			Group: group, Authorizer: group, Scopes: holds,
		},
		"a member's session without the method": authn.GroupSession{
			Group: group, Authorizer: alice, Scopes: other,
		},
	} {
		t.Run(name, func(t *testing.T) {
			sp := NewServiceProxy(
				authntest.AuthenticatesAs(caller, acme),
				h,
				dir,
				httpx.NewClient(),
			)
			w := httptest.NewRecorder()
			r := httptest.NewRequest(
				http.MethodGet, "/xrpc/"+method, http.NoBody,
			)
			r.Header.Set("Atproto-Proxy", targetDID+"#atgrp")
			sp(neverNext(t)).ServeHTTP(w, r)

			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			var body struct{ Error string }
			require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
			require.Equal(t, "Forbidden", body.Error)
		})
	}

	// A current member's session holding the method gets as far as the
	// signing key, which this hive does not hold for the group.
	sp := NewServiceProxy(
		authntest.AuthenticatesAs(
			authn.GroupSession{Group: group, Authorizer: alice, Scopes: holds}, acme,
		),
		h, dir, httpx.NewClient(),
	)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(
		http.MethodGet, "/xrpc/"+method, http.NoBody,
	)
	r.Header.Set("Atproto-Proxy", targetDID+"#atgrp")
	sp(neverNext(t)).ServeHTTP(w, r)
	var body struct{ Error string }
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	require.Equal(t, "AccountNotHosted", body.Error)
}

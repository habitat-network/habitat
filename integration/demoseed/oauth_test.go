package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/scope"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// fakeAuthServer plays pear's OAuth endpoints: the metadata document, PAR,
// an authorize endpoint that "approves" at once by redirecting back, and the
// token endpoint.
type fakeAuthServer struct {
	t   *testing.T
	srv *httptest.Server

	mu    sync.Mutex
	par   url.Values // the pushed request
	token url.Values // the token request
	// redirect, when set, replaces the approving redirect's query.
	redirect func(state string) url.Values
}

func newFakeAuthServer(t *testing.T) *fakeAuthServer {
	f := &fakeAuthServer{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server",
		func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                                f.srv.URL,
				"authorization_endpoint":                f.srv.URL + "/oauth/authorize",
				"token_endpoint":                        f.srv.URL + "/oauth/token",
				"pushed_authorization_request_endpoint": f.srv.URL + "/oauth/par",
			})
		})
	mux.HandleFunc("/oauth/par", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		f.mu.Lock()
		f.par = r.PostForm
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"request_uri": "urn:ietf:params:oauth:request_uri:abc", "expires_in": 300,
		})
	})
	mux.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		par, redirect := f.par, f.redirect
		f.mu.Unlock()
		if r.URL.Query().Get("request_uri") != "urn:ietf:params:oauth:request_uri:abc" ||
			r.URL.Query().Get("client_id") != par.Get("client_id") {
			http.Error(w, "unknown request", http.StatusBadRequest)
			return
		}
		q := url.Values{"code": {"code-1"}, "state": {par.Get("state")}, "iss": {f.srv.URL}}
		if redirect != nil {
			q = redirect(par.Get("state"))
		}
		http.Redirect(w, r, par.Get("redirect_uri")+"?"+q.Encode(), http.StatusSeeOther)
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		f.mu.Lock()
		f.token = r.PostForm
		challenge := f.par.Get("code_challenge")
		f.mu.Unlock()
		// Pear records a group's grant under a record key derived from the
		// client id, and fails the exchange when that key would be too long.
		if _, err := habitat_syntax.AppAccessRkey(r.PostForm.Get("client_id")); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "server_error", "error_description": err.Error(),
			})
			return
		}
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("code") != "code-1" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "invalid_grant", "error_description": "bad code or verifier",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "tok-123", "token_type": "DPoP", "sub": testOrg,
		})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// browser plays the person: it opens the URL and follows the redirect back
// to the seeder's loopback listener.
func browser(t *testing.T) func(string) {
	return func(u string) {
		go func() {
			resp, err := http.Get(u)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
	}
}

func (f *fakeAuthServer) config(t *testing.T) AuthConfig {
	return AuthConfig{
		Pear:    f.srv.URL,
		OrgDID:  testOrg,
		Scope:   Scope(testOrg),
		Open:    browser(t),
		Timeout: 5 * time.Second,
		HTTP:    f.srv.Client(),
	}
}

func TestAuthorizeHappyPath(t *testing.T) {
	f := newFakeAuthServer(t)
	token, err := Authorize(t.Context(), f.config(t))
	require.NoError(t, err)
	require.Equal(t, "tok-123", token)

	require.Equal(t, testOrg, f.par.Get("login_hint"))
	require.Equal(t, "S256", f.par.Get("code_challenge_method"))
	require.Equal(t, "code", f.par.Get("response_type"))
	require.Equal(t, Scope(testOrg), f.par.Get("scope"))
	require.NotEmpty(t, f.par.Get("state"))

	// The client id is the atproto localhost form, declaring the redirect
	// URI and scope it uses.
	clientID := f.par.Get("client_id")
	require.True(t, strings.HasPrefix(clientID, "http://localhost?"), clientID)
	parsed, err := url.Parse(clientID)
	require.NoError(t, err)
	redirect := f.par.Get("redirect_uri")
	require.Equal(t, redirect, parsed.Query().Get("redirect_uri"))
	require.Equal(t, Scope(testOrg), parsed.Query().Get("scope"))
	require.Regexp(t, `^http://127\.0\.0\.1:\d+/callback$`, redirect)
	require.LessOrEqual(t, len(clientID), maxClientIDBytes)

	require.Equal(t, "authorization_code", f.token.Get("grant_type"))
	require.Equal(t, clientID, f.token.Get("client_id"))
	require.Equal(t, redirect, f.token.Get("redirect_uri"))
	// The fake only issues the token for the verifier matching the pushed
	// challenge, so reaching here proves they match.
	require.NotEmpty(t, f.token.Get("code_verifier"))

	// The loopback listener is closed once the flow ends.
	_, err = net.DialTimeout(
		"tcp",
		strings.TrimPrefix(strings.TrimSuffix(redirect, "/callback"), "http://"),
		time.Second,
	)
	require.Error(t, err)
}

func TestAuthorizeDenied(t *testing.T) {
	f := newFakeAuthServer(t)
	f.redirect = func(state string) url.Values {
		return url.Values{
			"error": {"access_denied"}, "error_description": {"the person said no"},
			"state": {state},
		}
	}
	_, err := Authorize(t.Context(), f.config(t))
	require.ErrorContains(t, err, "access_denied")
	require.ErrorContains(t, err, "the person said no")
	require.Nil(t, f.token, "no token request after a denial")
}

func TestAuthorizeStateMismatch(t *testing.T) {
	f := newFakeAuthServer(t)
	f.redirect = func(string) url.Values {
		return url.Values{"code": {"code-1"}, "state": {"someone-elses"}}
	}
	_, err := Authorize(t.Context(), f.config(t))
	require.ErrorContains(t, err, "state")
	require.Nil(t, f.token, "the code is not exchanged when the state is wrong")
}

func TestAuthorizeTimesOut(t *testing.T) {
	f := newFakeAuthServer(t)
	cfg := f.config(t)
	var opened string
	cfg.Open = func(u string) { opened = u }
	cfg.Timeout = 50 * time.Millisecond
	_, err := Authorize(t.Context(), cfg)
	require.ErrorContains(t, err, "timed out")

	require.Contains(t, opened, f.srv.URL+"/oauth/authorize?")
	redirect, err := url.Parse(f.par.Get("redirect_uri"))
	require.NoError(t, err)
	_, err = net.DialTimeout("tcp", redirect.Host, time.Second)
	require.Error(t, err, "the listener is closed after a timeout")
}

func TestAuthorizeReportsTokenError(t *testing.T) {
	f := newFakeAuthServer(t)
	f.redirect = func(state string) url.Values {
		return url.Values{"code": {"wrong-code"}, "state": {state}}
	}
	_, err := Authorize(t.Context(), f.config(t))
	require.ErrorContains(t, err, "invalid_grant")
}

func TestScopeCoversSpacesAndStaysShort(t *testing.T) {
	fields := strings.Fields(Scope(testOrg))
	require.Contains(t, fields, "atproto")
	require.Len(t, fields, 2)
	// The scope travels inside the localhost client id, which pear caps
	// (see maxClientIDBytes); leave room for the redirect URI.
	require.Less(t, len(url.QueryEscape(Scope(testOrg))), 250)
}

// TestScopeIsAcceptedByPear parses the scope with pear's own scope package
// and checks it covers what the seeder does, for the org's spaces only.
func TestScopeIsAcceptedByPear(t *testing.T) {
	org := syntax.DID(testOrg)
	var raws []string
	for _, raw := range strings.Fields(Scope(testOrg)) {
		if raw != "atproto" {
			raws = append(raws, raw)
		}
	}
	set, err := scope.ParseSet(raws, org)
	require.NoError(t, err)

	for _, spaceType := range SpaceTypes {
		space, err := habitat_syntax.ParseSpaceURI(SpaceRef{spaceType, "some-key"}.URI(testOrg))
		require.NoError(t, err)
		require.True(t, set.AllowsManage(space, scope.ActionCreate), "create %s", spaceType)
		require.True(t, set.AllowsManage(space, scope.ActionUpdate), "manage %s", spaceType)
		require.Equal(t, scope.ReadAll, set.ReadAccess(space), "read %s", spaceType)
		require.True(t, set.WritesIn(space), "write %s", spaceType)
		for _, action := range []scope.Action{scope.ActionCreate, scope.ActionUpdate} {
			require.True(t, set.AllowsRecord(space, syntax.NSID(spaceType+".info"), action),
				"%s %s.info", action, spaceType)
		}
		require.False(t, set.AllowsManage(space, scope.ActionDelete), "never deletes a space")

		other, err := habitat_syntax.ParseSpaceURI(
			SpaceRef{spaceType, "some-key"}.URI("did:web:other.test"))
		require.NoError(t, err)
		require.False(t, set.WritesIn(other), "nothing outside the org")
		require.Equal(t, scope.ReadNone, set.ReadAccess(other))
	}
}

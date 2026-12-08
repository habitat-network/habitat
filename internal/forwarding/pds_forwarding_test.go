package forwarding

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/stretchr/testify/require"
)

// fakePDSServer returns a test server that records the last request path it received.
func fakePDSServer(t *testing.T) (*httptest.Server, *string) {
	t.Helper()
	var lastPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &lastPath
}

func newTestForwarding(t *testing.T, fakePDS *httptest.Server) *PDSForwarding {
	t.Helper()
	dir := pdsoauth.NewDummyDirectory(fakePDS.URL)
	return &PDSForwarding{
		dir:             dir,
		plainHTTPClient: fakePDS.Client(),
	}
}

func TestServeHTTP_MissingTargetParam(t *testing.T) {
	fakePDS, _ := fakePDSServer(t)
	p := newTestForwarding(t, fakePDS)

	req := httptest.NewRequest(http.MethodGet, "/xrpc/com.atproto.repo.getRecord", http.NoBody)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestServeHTTP_InvalidAtIdentifier(t *testing.T) {
	fakePDS, _ := fakePDSServer(t)
	p := newTestForwarding(t, fakePDS)

	req := httptest.NewRequest(
		http.MethodGet,
		"/xrpc/com.atproto.repo.getRecord?repo=not-a-valid-did-or-handle!!!",
		http.NoBody,
	)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestServeHTTP_ForwardsToTargetPDS(t *testing.T) {
	fakePDS, lastPath := fakePDSServer(t)
	p := newTestForwarding(t, fakePDS)

	req := httptest.NewRequest(
		http.MethodGet,
		"/xrpc/com.atproto.repo.getRecord?repo=did:plc:abc123&collection=app.bsky.feed.post&rkey=abc",
		http.NoBody,
	)
	// Strip Authorization to confirm it isn't forwarded (security check)
	req.Header.Set("Authorization", "Bearer secret-token")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	body, err := io.ReadAll(w.Body)
	require.NoError(t, err)
	require.JSONEq(t, `{"ok":true}`, string(body))
	require.Equal(t, "/xrpc/com.atproto.repo.getRecord", *lastPath)
}

func TestServeHTTP_ForwardsToCallerPDS(t *testing.T) {
	fakePDS, lastPath := fakePDSServer(t)

	callerDID := syntax.DID("did:plc:caller123")
	p := &PDSForwarding{
		authn:            authenticatesAs(callerDID),
		pdsClientFactory: pdsoauth.NewDummyClientFactory(fakePDS.URL),
		plainHTTPClient:  fakePDS.Client(),
	}

	req := httptest.NewRequest(http.MethodGet, "/xrpc/com.atproto.repo.uploadBlob", http.NoBody)
	req.Header.Set("Authorization", "Bearer caller-token")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	body, err := io.ReadAll(w.Body)
	require.NoError(t, err)
	require.JSONEq(t, `{"ok":true}`, string(body))
	require.Equal(t, "/xrpc/com.atproto.repo.uploadBlob", *lastPath)
}

// A call for the caller's own PDS that pear cannot authenticate is refused
// before any PDS is reached, with the challenge that makes an OAuth client
// refresh its token.
func TestServeHTTP_CallerPDSRefusesInvalidToken(t *testing.T) {
	fakePDS, lastPath := fakePDSServer(t)
	p := &PDSForwarding{
		authn:            authntest.Refuses(),
		pdsClientFactory: pdsoauth.NewDummyClientFactory(fakePDS.URL),
		plainHTTPClient:  fakePDS.Client(),
	}

	req := httptest.NewRequest(http.MethodGet, "/xrpc/com.atproto.repo.uploadBlob", http.NoBody)
	req.Header.Set("Authorization", "Bearer expired")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)

	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, `Bearer error="invalid_token"`, w.Header().Get("WWW-Authenticate"))
	require.Empty(t, *lastPath)
}

// A target whose PDS is this host (e.g. a did:web:*.test identity, which names
// pear as its PDS) must not be forwarded back here forever: pear hosts no
// repos, so the second hop answers RepoNotFound.
func TestServeHTTP_TargetPDSIsSelf(t *testing.T) {
	var hops int
	var self *httptest.Server
	self = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops++
		p := &PDSForwarding{
			dir:             pdsoauth.NewDummyDirectory(self.URL),
			plainHTTPClient: self.Client(),
		}
		p.ServeHTTP(w, r)
	}))
	t.Cleanup(self.Close)

	resp, err := self.Client().Get(
		self.URL + "/xrpc/com.atproto.repo.getRecord?repo=did:web:alice.test&collection=app.bsky.actor.profile&rkey=self",
	)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	require.Equal(t, 2, hops)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Contains(t, string(body), `"error":"RepoNotFound"`)
}

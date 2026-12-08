package forwarding

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/stretchr/testify/require"
)

// upstream is a fake host that counts the requests reaching it and keeps the
// headers of the last one.
type upstream struct {
	*httptest.Server
	hits   atomic.Int32
	header http.Header
}

func newUpstream(t *testing.T, handler http.HandlerFunc) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		u.header = r.Header.Clone()
		handler(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

const getRecordPath = "/xrpc/com.atproto.repo.getRecord?repo=did:plc:abc123&collection=a.b.c&rkey=self"

// An unauthenticated caller names the repo, and a did:web names any host as
// its PDS: with the client pear runs with, a private address is never dialed.
func TestPDSForwardingTargetRefusesPrivateAddress(t *testing.T) {
	internal := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("internal secret"))
	})
	p := NewPDSForwarding(
		nil, nil, pdsoauth.NewDummyDirectory(internal.URL), httpx.NewPublicClient(),
	)

	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, getRecordPath, http.NoBody))

	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Zero(t, internal.hits.Load())
	require.JSONEq(
		t,
		`{"error":"UpstreamFailure","message":"Upstream service unreachable"}`,
		w.Body.String(),
	)
}

// A public PDS could otherwise send pear on to an internal address.
func TestPDSForwardingTargetDoesNotFollowRedirect(t *testing.T) {
	internal := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("internal secret"))
	})
	pds := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+"/latest/meta-data", http.StatusFound)
	})
	p := NewPDSForwarding(nil, nil, pdsoauth.NewDummyDirectory(pds.URL), pds.Client())

	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, getRecordPath, http.NoBody))

	require.Equal(t, http.StatusBadGateway, w.Code)
	require.EqualValues(t, 1, pds.hits.Load())
	require.Zero(t, internal.hits.Load())
	require.Empty(t, w.Header().Get("Location"))
	require.NotContains(t, w.Body.String(), "internal secret")
}

func TestPDSForwardingTargetPassesOnlyAllowedHeaders(t *testing.T) {
	pds := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "session=attacker; Path=/")
		w.Header().Set("X-Custom", "nope")
		w.Header().Set("Content-Security-Policy", "default-src *")
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Atproto-Repo-Rev", "rev1")
		_, _ = w.Write([]byte("<script>alert(1)</script>"))
	})
	p := NewPDSForwarding(nil, nil, pdsoauth.NewDummyDirectory(pds.URL), pds.Client())

	r := httptest.NewRequest(http.MethodGet, getRecordPath, http.NoBody)
	r.Header.Set("Cookie", "habitat_session=secret")
	r.Header.Set("Authorization", "Bearer secret-token")
	r.Header.Set("DPoP", "proof")
	r.Header.Set("X-Custom", "nope")
	r.Header.Set("Accept-Language", "en")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)

	require.Equal(t, http.StatusOK, w.Code)
	// To the PDS: nothing that identifies the caller to pear.
	require.Empty(t, pds.header.Get("Cookie"))
	require.Empty(t, pds.header.Get("Authorization"))
	require.Empty(t, pds.header.Get("DPoP"))
	require.Empty(t, pds.header.Get("X-Custom"))
	require.Equal(t, "en", pds.header.Get("Accept-Language"))
	require.Equal(t, "1", pds.header.Get(forwardedHeader))
	// Back to the caller: nothing that acts on pear's origin.
	require.Empty(t, w.Header().Values("Set-Cookie"))
	require.Empty(t, w.Header().Get("X-Custom"))
	require.Equal(t, "rev1", w.Header().Get("Atproto-Repo-Rev"))
	require.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	require.Equal(
		t,
		[]string{"default-src 'none'; sandbox"},
		w.Header().Values("Content-Security-Policy"),
	)
}

// A failure is rebuilt as an XRPC error: its name and message are kept, its
// body and headers are not.
func TestPDSForwardingTargetRebuildsFailure(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		status  int
		body    string
	}{
		{
			name: "xrpc error is kept",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Set-Cookie", "a=b")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"RecordNotFound","message":"no record"}`))
			},
			status: http.StatusBadRequest,
			body:   `{"error":"RecordNotFound","message":"no record"}`,
		},
		{
			name: "html is not reflected",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("<script>alert(1)</script>"))
			},
			status: http.StatusNotFound,
			body:   `{"error":"XRPCNotSupported","message":"XRPCNotSupported"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pds := newUpstream(t, tt.handler)
			p := NewPDSForwarding(nil, nil, pdsoauth.NewDummyDirectory(pds.URL), pds.Client())

			w := httptest.NewRecorder()
			p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, getRecordPath, http.NoBody))

			require.Equal(t, tt.status, w.Code)
			require.JSONEq(t, tt.body, w.Body.String())
			require.Equal(t, "application/json", w.Header().Get("Content-Type"))
			require.Empty(t, w.Header().Values("Set-Cookie"))
		})
	}
}

func TestPDSForwardingTargetLookupFails(t *testing.T) {
	p := NewPDSForwarding(nil, nil, identity.NewMockDirectory(), httpx.NewPublicClient())

	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, getRecordPath, http.NoBody))

	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Contains(t, w.Body.String(), `"error":"UpstreamFailure"`)
}

// The caller's cookies are pear's session; their PDS has no use for them.
func TestPDSForwardingCallerPassesOnlyAllowedHeaders(t *testing.T) {
	var gotBody string
	pds := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		gotBody = string(body)
		w.Header().Set("Set-Cookie", "a=b")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	p := NewPDSForwarding(
		successValidator("did:plc:caller123"),
		pdsoauth.NewDummyClientFactory(pds.URL),
		nil,
		pds.Client(),
	)

	r := httptest.NewRequest(
		http.MethodPost, "/xrpc/com.atproto.repo.createRecord", strings.NewReader(`{"a":1}`),
	)
	r.Header.Set("Cookie", "habitat_session=secret")
	r.Header.Set("Authorization", "Bearer pear-token")
	r.Header.Set("X-Custom", "nope")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)

	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"ok":true}`, w.Body.String())
	require.JSONEq(t, `{"a":1}`, gotBody)
	require.Equal(t, "application/json", pds.header.Get("Content-Type"))
	require.Empty(t, pds.header.Get("Cookie"))
	require.Empty(t, pds.header.Get("Authorization"))
	require.Empty(t, pds.header.Get("X-Custom"))
	require.Empty(t, w.Header().Values("Set-Cookie"))
	require.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
}

// stalledClient never answers: its requests end only when their context does.
type stalledClient struct{}

func (stalledClient) Do(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestForwardGivesUpOnIdleUpstream(t *testing.T) {
	target, err := url.Parse("https://pds.example.com/xrpc/com.atproto.sync.getRepo")
	require.NoError(t, err)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/com.atproto.sync.getRepo", http.NoBody)
	forward(w, r, target, stalledClient{}, nil, time.Millisecond)

	require.Equal(t, http.StatusGatewayTimeout, w.Code)
	require.Contains(t, w.Body.String(), `"error":"UpstreamTimeout"`)
}

// The caller names the service's DID, and a did:web names any host: with the
// client pear runs with, a private address is never dialed.
func TestServiceProxyRefusesPrivateAddress(t *testing.T) {
	h := newTestServiceProxyHive(t)
	callerID, err := h.MintIdentity(context.Background(), "alice", "org")
	require.NoError(t, err)

	internal := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("internal secret"))
	})
	const targetDID = "did:web:host.test"
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:      syntax.DID(targetDID),
		Services: map[string]identity.ServiceEndpoint{"svc": {URL: internal.URL}},
	})
	sp := NewServiceProxy(successValidator(callerID.DID), h, dir, httpx.NewPublicClient())

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/xrpc/app.bsky.feed.getTimeline", http.NoBody)
	r.Header.Set("Atproto-Proxy", targetDID+"#svc")
	sp(neverNext(t)).ServeHTTP(w, r)

	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Zero(t, internal.hits.Load())
}

func TestServiceProxyDoesNotFollowRedirect(t *testing.T) {
	internal := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("internal secret"))
	})
	w := proxyTo(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL, http.StatusTemporaryRedirect)
	}, func(*http.Request) {}, http.MethodGet, "app.bsky.feed.getTimeline")

	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Zero(t, internal.hits.Load())
}

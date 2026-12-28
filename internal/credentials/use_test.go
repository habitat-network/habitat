package credentials_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/credtest"
	"github.com/habitat-network/habitat/internal/httpx"
)

const (
	alice       = syntax.DID("did:plc:alice")
	bob         = syntax.DID("did:plc:bob")
	externalApp = credentials.ConsumerID("https://app.example/client.json")
)

func newConn(
	t *testing.T,
	s *credentials.Store,
	org, member syntax.DID,
	p credentials.ProviderID,
) credentials.ConnectionID {
	t.Helper()
	id, err := s.InsertConnection(t.Context(), org, member, p, "", "c", nil,
		credentials.Credential{Data: []byte("x")})
	require.NoError(t, err)
	return id
}

func use(org syntax.DID, c credentials.ConnectionID, who credentials.ConsumerID) credentials.Use {
	return credentials.Use{Org: org, Connection: c, Consumer: who, Actor: alice}
}

func lastEvent(t *testing.T, s *credentials.Store, org syntax.DID) credentials.Event {
	t.Helper()
	evs, err := s.ListEvents(t.Context(), org, "", 1, time.Time{})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	return evs[0]
}

func TestGetActive(t *testing.T) {
	const active, reauth, revoked = credentials.StatusActive,
		credentials.StatusNeedsReauth, credentials.StatusRevoked
	for name, tc := range map[string]struct {
		owner  syntax.DID
		status credentials.Status
		// org and member are whose connection is asked for.
		org, member syntax.DID
		want        error
	}{
		"the org's":               {"", active, orgA, "", nil},
		"a member's":              {alice, active, orgA, alice, nil},
		"another org's":           {"", active, orgB, "", credentials.ErrNotFound},
		"another member's":        {alice, active, orgA, bob, credentials.ErrNotFound},
		"a member's as the org's": {alice, active, orgA, "", credentials.ErrNotFound},
		"the org's as a member's": {"", active, orgA, alice, credentials.ErrNotFound},
		"needs reauth":            {"", reauth, orgA, "", credentials.ErrInactive},
		"revoked":                 {alice, revoked, orgA, alice, credentials.ErrInactive},
	} {
		t.Run(name, func(t *testing.T) {
			s, db, _ := newStore(t)
			id := newConn(t, s, orgA, tc.owner, "fake.example")
			require.NoError(t, db.Exec(
				"UPDATE credential_connections SET status = ? WHERE id = ?", tc.status, id).Error)

			got, err := s.GetActive(t.Context(), tc.org, tc.member, id)
			require.ErrorIs(t, err, tc.want)
			if tc.want == nil {
				require.Equal(t, id, got)
			}
		})
	}
}

// Every kind of use records why its connection couldn't be used, once.
func TestUnusableConnectionRecorded(t *testing.T) {
	uses := map[credentials.Action]func(*testing.T, *useEnv) error{
		credentials.ActionProxy: func(t *testing.T, e *useEnv) error {
			_, err := roundTrip(t, transport(t, e),
				newRequest(t, http.MethodGet, "https://127.0.0.1/", nil))
			return err
		},
		credentials.ActionToken: func(t *testing.T, e *useEnv) error {
			_, err := e.s.AccessToken(t.Context(), e.u)
			return err
		},
		credentials.ActionVerify: func(t *testing.T, e *useEnv) error {
			return e.s.VerifyWebhook(t.Context(), e.u, nil, nil)
		},
	}
	for action, use := range uses {
		for detail, want := range map[string]error{
			"not_found": credentials.ErrNotFound, "inactive": credentials.ErrInactive,
		} {
			t.Run(string(action)+" "+detail, func(t *testing.T) {
				e := newUseEnv(t, credentials.ConsumerMCPGateway)
				if want == credentials.ErrNotFound {
					e.u.Member = bob
				} else {
					e.fake.RefreshFunc = func(credentials.Source) (credentials.Credential, error) {
						return credentials.Credential{}, credentials.ErrReauthRequired
					}
					_, _, err := e.s.Fresh(t.Context(), orgA, e.conn, true)
					require.ErrorIs(t, err, credentials.ErrInactive)
				}

				require.ErrorIs(t, use(t, e), want)

				evs, err := e.s.ListEvents(t.Context(), orgA, "", 0, time.Time{})
				require.NoError(t, err)
				evs = slices.DeleteFunc(evs, func(ev credentials.Event) bool {
					return ev.Action != string(action)
				})
				require.Len(t, evs, 1)
				require.Equal(t, "denied", evs[0].Outcome)
				require.Equal(t, detail, evs[0].Detail)
				require.Equal(t, credentials.ConsumerMCPGateway, evs[0].Consumer)
			})
		}
	}
}

// useEnv is a store whose fake provider allows 127.0.0.1, holding one org
// connection used by a consumer.
type useEnv struct {
	s    *credentials.Store
	fake *credtest.FakeProvider
	conn credentials.ConnectionID
	u    credentials.Use
}

func newUseEnv(
	t *testing.T,
	consumer credentials.ConsumerID,
	opts ...credentials.Option,
) *useEnv {
	t.Helper()
	s, _, fake := newStore(t, opts...)
	fake.Host = "127.0.0.1"
	id, err := s.InsertConnection(t.Context(), orgA, "", "fake.example", "", "c", nil,
		credentials.Credential{Data: []byte("tok-1"), ExpiresAt: time.Now().Add(time.Hour)})
	require.NoError(t, err)
	return &useEnv{s: s, fake: fake, conn: id, u: use(orgA, id, consumer)}
}

// proxyEnv is a useEnv for the MCP gateway whose clients reach ts.
func proxyEnv(t *testing.T, ts *httptest.Server) *useEnv {
	t.Helper()
	return newUseEnv(t, credentials.ConsumerMCPGateway,
		credentials.WithHTTPClients(ts.Client(), ts.Client()))
}

// hits counts requests to a handler.
type hits struct {
	n atomic.Int64
	h http.HandlerFunc
}

func (c *hits) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.n.Add(1)
	if c.h != nil {
		c.h(w, r)
	}
}

func newServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *hits) {
	t.Helper()
	c := &hits{h: h}
	ts := httptest.NewTLSServer(c)
	t.Cleanup(ts.Close)
	return ts, c
}

func transport(t *testing.T, e *useEnv) http.RoundTripper {
	t.Helper()
	return e.s.Transport(e.u)
}

func newRequest(t *testing.T, method, url string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	require.NoError(t, err)
	return req
}

// result is a response's status and headers; roundTrip closes its body.
type result struct {
	StatusCode int
	Header     http.Header
}

func roundTrip(t *testing.T, rt http.RoundTripper, req *http.Request) (result, error) {
	t.Helper()
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return result{}, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	require.NoError(t, resp.Body.Close())
	return result{StatusCode: resp.StatusCode, Header: resp.Header}, nil
}

func proxyEvents(t *testing.T, s *credentials.Store) []credentials.Event {
	t.Helper()
	require.NoError(t, s.Flush(t.Context()))
	evs, err := s.ListEvents(t.Context(), orgA, "", 0, time.Time{})
	require.NoError(t, err)
	var out []credentials.Event
	for _, ev := range evs {
		if ev.Action == "proxy" {
			out = append(out, ev)
		}
	}
	return out
}

func TestTransportInjectsCredential(t *testing.T) {
	var got atomic.Value
	ts, _ := newServer(t, func(_ http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
	})
	e := proxyEnv(t, ts)

	req := newRequest(t, http.MethodGet, ts.URL+"/v1/x?q=s3cret", nil)
	resp, err := roundTrip(t, transport(t, e), req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "Bearer tok-1", got.Load())

	evs := proxyEvents(t, e.s)
	require.Len(t, evs, 1)
	require.Equal(t, "ok", evs[0].Outcome)
	require.Equal(t, http.MethodGet, evs[0].Method)
	require.Equal(t, strings.TrimPrefix(ts.URL, "https://"), evs[0].Host)
	require.Equal(t, "/v1/x", evs[0].Path)

	c, err := e.s.GetConnection(t.Context(), orgA, e.conn)
	require.NoError(t, err)
	require.False(t, c.LastUsedAt.IsZero())
}

func TestTransportRejectsOtherHost(t *testing.T) {
	ts, seen := newServer(t, nil)
	e := proxyEnv(t, ts)
	rt := transport(t, e)
	port := ts.URL[strings.LastIndex(ts.URL, ":"):]

	t.Run("other host", func(t *testing.T) {
		_, err := roundTrip(t, rt, newRequest(t, http.MethodGet, "https://localhost"+port+"/", nil))
		require.ErrorIs(t, err, credentials.ErrHostNotAllowed)
	})
	t.Run("host header override", func(t *testing.T) {
		req := newRequest(t, http.MethodGet, ts.URL+"/", nil)
		req.Host = "evil.example.com"
		_, err := roundTrip(t, rt, req)
		require.ErrorIs(t, err, credentials.ErrHostNotAllowed)
	})
	t.Run("empty host", func(t *testing.T) {
		req := newRequest(t, http.MethodGet, ts.URL+"/", nil)
		req.URL.Host = ""
		_, err := roundTrip(t, rt, req)
		require.ErrorIs(t, err, credentials.ErrHostNotAllowed)
	})
	t.Run("external consumer over http", func(t *testing.T) {
		ext := newUseEnv(t, externalApp,
			credentials.WithHTTPClients(ts.Client(), ts.Client()))
		url := "http://" + strings.TrimPrefix(ts.URL, "https://") + "/"
		_, err := roundTrip(t, transport(t, ext), newRequest(t, http.MethodGet, url, nil))
		require.ErrorIs(t, err, credentials.ErrHostNotAllowed)
	})
	require.Zero(t, seen.n.Load())
	evs := proxyEvents(t, e.s)
	require.NotEmpty(t, evs)
	require.Equal(t, "denied", evs[0].Outcome)
	require.Equal(t, "host_not_allowed", evs[0].Detail)
}

func TestTransportRejectsCallerAuthorization(t *testing.T) {
	ts, seen := newServer(t, nil)
	e := proxyEnv(t, ts)
	rt := transport(t, e)
	for _, h := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		t.Run(h, func(t *testing.T) {
			req := newRequest(t, http.MethodGet, ts.URL+"/", nil)
			req.Header.Set(h, "caller-value")
			_, err := roundTrip(t, rt, req)
			require.ErrorIs(t, err, credentials.ErrHeaderNotAllowed)
		})
	}
	t.Run("non-canonical key", func(t *testing.T) {
		req := newRequest(t, http.MethodGet, ts.URL+"/", nil)
		req.Header["authorization"] = []string{"caller-value"}
		_, err := roundTrip(t, rt, req)
		require.ErrorIs(t, err, credentials.ErrHeaderNotAllowed)
	})
	t.Run("userinfo", func(t *testing.T) {
		url := "https://user:pass@" + strings.TrimPrefix(ts.URL, "https://") + "/"
		_, err := roundTrip(t, rt, newRequest(t, http.MethodGet, url, nil))
		require.ErrorIs(t, err, credentials.ErrHeaderNotAllowed)
	})
	require.Zero(t, seen.n.Load())
}

func TestTransportDoesNotFollowRedirect(t *testing.T) {
	other, otherSeen := newServer(t, nil)
	ts, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/stolen", http.StatusFound)
	})
	e := proxyEnv(t, ts)

	resp, err := roundTrip(t, transport(t, e), newRequest(t, http.MethodGet, ts.URL+"/", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusFound, resp.StatusCode)
	require.Equal(t, other.URL+"/stolen", resp.Header.Get("Location"))
	require.Zero(t, otherSeen.n.Load())
}

func TestTransportRetriesOn401(t *testing.T) {
	var auths []string
	ts, seen := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		body, _ := io.ReadAll(r.Body)
		if string(body) != "payload" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok-2" {
			w.WriteHeader(http.StatusUnauthorized)
		}
	})
	e := proxyEnv(t, ts)
	e.fake.RefreshFunc = func(credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{
			Data:      []byte("tok-2"),
			ExpiresAt: time.Now().Add(time.Hour),
		}, nil
	}

	resp, err := roundTrip(t, transport(t, e),
		newRequest(t, http.MethodPost, ts.URL+"/", strings.NewReader("payload")))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, int64(1), e.fake.RefreshCalls.Load())
	require.Equal(t, int64(2), seen.n.Load())
	require.Equal(t, []string{"Bearer tok-1", "Bearer tok-2"}, auths)
}

func TestTransportStripsSetCookie(t *testing.T) {
	ts, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Set-Cookie", "session=abc")
		w.Header().Set("X-Other", "kept")
	})
	e := proxyEnv(t, ts)

	resp, err := roundTrip(t, transport(t, e), newRequest(t, http.MethodGet, ts.URL+"/", nil))
	require.NoError(t, err)
	require.Empty(t, resp.Header.Values("Set-Cookie"))
	require.Equal(t, "kept", resp.Header.Get("X-Other"))
}

func TestTransportBodyVisibleToAuthorize(t *testing.T) {
	body := strings.Repeat("signed body ", 1000)
	ts, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(got)
		if string(got) != body || r.Header.Get("X-Body-Sha256") != hex.EncodeToString(sum[:]) {
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	e := proxyEnv(t, ts)
	e.fake.AuthorizeFunc = func(req *http.Request, _ credentials.Source) error {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		req.Header.Set("X-Body-Sha256", hex.EncodeToString(sum[:]))
		return nil
	}

	resp, err := roundTrip(t, transport(t, e),
		newRequest(t, http.MethodPost, ts.URL+"/", strings.NewReader(body)))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestTransportDeletedMidUse(t *testing.T) {
	ts, seen := newServer(t, nil)
	e := proxyEnv(t, ts)
	rt := transport(t, e)
	require.NoError(t, e.s.DeleteConnection(t.Context(), orgA, e.conn, alice))

	_, err := roundTrip(t, rt, newRequest(t, http.MethodGet, ts.URL+"/", nil))
	require.ErrorIs(t, err, credentials.ErrNotFound)
	require.Zero(t, seen.n.Load())
}

// newClientCert makes a CA and a client certificate it signed.
func newClientCert(t *testing.T) (*x509.CertPool, tls.Certificate) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	ca, err := x509.ParseCertificate(caDER)
	require.NoError(t, err)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "test client"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return pool, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestTransportTLSConfig(t *testing.T) {
	pool, cert := newClientCert(t)
	c := &hits{}
	ts := httptest.NewUnstartedServer(c)
	ts.TLS = &tls.Config{
		MinVersion: tls.VersionTLS12,
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  pool,
	}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	e := proxyEnv(t, ts)

	_, err := roundTrip(t, transport(t, e), newRequest(t, http.MethodGet, ts.URL+"/", nil))
	require.Error(t, err)

	e.fake.TLSConfigFunc = func(credentials.Source) (*tls.Config, error) {
		// Only the client certificate is taken: the empty RootCAs and wrong
		// ServerName would fail server verification if they were used.
		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
			RootCAs:      x509.NewCertPool(),
			ServerName:   "evil.example.com",
		}, nil
	}
	resp, err := roundTrip(t, transport(t, e), newRequest(t, http.MethodGet, ts.URL+"/", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, int64(1), c.n.Load())
}

func TestExternalConsumerPrivateHostRefused(t *testing.T) {
	ts, seen := newServer(t, nil)
	e := newUseEnv(t, externalApp)

	_, err := roundTrip(t, transport(t, e), newRequest(t, http.MethodGet, ts.URL+"/", nil))
	require.ErrorIs(t, err, httpx.ErrNonPublicAddress)
	require.Zero(t, seen.n.Load())
	evs := proxyEvents(t, e.s)
	require.Len(t, evs, 1)
	require.Equal(t, "error", evs[0].Outcome)
	require.Equal(t, "upstream_error", evs[0].Detail)
}

func TestAccessToken(t *testing.T) {
	e := newUseEnv(t, externalApp)
	e.fake.Exports = true
	tok, err := e.s.AccessToken(t.Context(), e.u)
	require.NoError(t, err)
	require.Equal(t, "tok-1", tok.AccessToken)
	require.Equal(t, "Bearer", tok.TokenType)
	require.False(t, tok.ExpiresAt.IsZero())
	ev := lastEvent(t, e.s, orgA)
	require.Equal(t, "token", ev.Action)
	require.Equal(t, "ok", ev.Outcome)
}

func TestAccessTokenNonExpiringRefused(t *testing.T) {
	s, _, fake := newStore(t)
	fake.Exports = true
	id, err := s.InsertConnection(t.Context(), orgA, "", "fake.example", "", "c", nil,
		credentials.Credential{Data: []byte("api-key")})
	require.NoError(t, err)

	tok, err := s.AccessToken(t.Context(), use(orgA, id, externalApp))
	require.ErrorIs(t, err, credentials.ErrNotSupported)
	require.Empty(t, tok.AccessToken)
}

func TestVerifyWebhook(t *testing.T) {
	e := newUseEnv(t, externalApp)
	body := []byte(`{"event":"push"}`)
	headers := http.Header{"X-Signature": {"sig"}}

	e.fake.WebhookSecretOK = true
	require.NoError(t, e.s.VerifyWebhook(t.Context(), e.u, body, headers))
	ev := lastEvent(t, e.s, orgA)
	require.Equal(t, "verify", ev.Action)
	require.Equal(t, "ok", ev.Outcome)

	e.fake.WebhookSecretOK = false
	err := e.s.VerifyWebhook(t.Context(), e.u, body, headers)
	require.ErrorIs(t, err, credentials.ErrInvalidSignature)
	ev = lastEvent(t, e.s, orgA)
	require.Equal(t, "verify", ev.Action)
	require.Equal(t, "denied", ev.Outcome)
}

func TestTransportBodyTooLarge(t *testing.T) {
	ts, seen := newServer(t, nil)
	e := proxyEnv(t, ts)
	restore := credentials.SetMaxProxyBody(8)
	t.Cleanup(restore)

	_, err := roundTrip(t, transport(t, e),
		newRequest(t, http.MethodPost, ts.URL+"/", bytes.NewReader([]byte("123456789"))))
	require.Error(t, err)
	require.Zero(t, seen.n.Load())
	evs := proxyEvents(t, e.s)
	require.Len(t, evs, 1)
	require.Equal(t, "denied", evs[0].Outcome)
	require.Equal(t, "body_too_large", evs[0].Detail)
}

func TestTransportRefusesTraceAndConnect(t *testing.T) {
	ts, seen := newServer(t, nil)
	e := proxyEnv(t, ts)
	for _, m := range []string{http.MethodTrace, http.MethodConnect} {
		_, err := roundTrip(t, transport(t, e), newRequest(t, m, ts.URL+"/", nil))
		require.ErrorIs(t, err, credentials.ErrMethodNotAllowed)
	}
	require.Zero(t, seen.n.Load())
	evs := proxyEvents(t, e.s)
	require.Len(t, evs, 2)
	require.Equal(t, "method_not_allowed", evs[0].Detail)
}

// A 401 whose refresh fails transiently returns the 401, and starts a
// cooldown: the next 401 does not call the source again.
func TestTransport401RefreshThrottled(t *testing.T) {
	ts, seen := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	e := proxyEnv(t, ts)
	e.fake.RefreshFunc = func(credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{}, errors.New("token endpoint down")
	}
	for range 3 {
		resp, err := roundTrip(t, transport(t, e), newRequest(t, http.MethodGet, ts.URL+"/", nil))
		require.NoError(t, err)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
	require.EqualValues(t, 3, seen.n.Load())
	require.EqualValues(t, 1, e.fake.RefreshCalls.Load())
}

// A request that reached the source is recorded even when the refresh after
// its 401 fails.
func TestTransport401RefreshFailureRecorded(t *testing.T) {
	ts, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	e := proxyEnv(t, ts)
	e.fake.RefreshFunc = func(credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{}, credentials.ErrReauthRequired
	}
	_, err := roundTrip(t, transport(t, e), newRequest(t, http.MethodGet, ts.URL+"/", nil))
	require.ErrorIs(t, err, credentials.ErrInactive)
	evs := proxyEvents(t, e.s)
	require.Len(t, evs, 1)
	require.Equal(t, "error", evs[0].Outcome)
	require.Equal(t, "retry_refresh_failed", evs[0].Detail)
}

// A use refused after the access check, because the refresh finds the
// connection needs reauthorization, is recorded against the consumer.
func TestTransportRefreshDenialRecorded(t *testing.T) {
	ts, seen := newServer(t, nil)
	e := newUseEnv(t, credentials.ConsumerMCPGateway,
		credentials.WithHTTPClients(ts.Client(), ts.Client()),
		credentials.WithRefreshMargin(2*time.Hour))
	e.fake.RefreshFunc = func(credentials.Source) (credentials.Credential, error) {
		return credentials.Credential{}, credentials.ErrReauthRequired
	}
	_, err := roundTrip(t, transport(t, e), newRequest(t, http.MethodGet, ts.URL+"/", nil))
	require.ErrorIs(t, err, credentials.ErrInactive)
	require.Zero(t, seen.n.Load())
	evs := proxyEvents(t, e.s)
	require.Len(t, evs, 1)
	require.Equal(t, "denied", evs[0].Outcome)
	require.Equal(t, "refresh_failed", evs[0].Detail)
	require.Equal(t, credentials.ConsumerMCPGateway, evs[0].Consumer)
}

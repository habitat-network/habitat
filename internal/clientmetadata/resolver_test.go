package clientmetadata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/stretchr/testify/require"
)

func testJWK(t *testing.T, kid string) (atcrypto.JWK, atcrypto.PublicKey) {
	t.Helper()
	priv, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	pub, err := priv.PublicKey()
	require.NoError(t, err)
	jwk, err := pub.JWK()
	require.NoError(t, err)
	jwk.KeyID = &kid
	return *jwk, pub
}

func TestResolverResolveAtprotoKey(t *testing.T) {
	t.Run("inline jwks", func(t *testing.T) {
		jwk, pub := testJWK(t, "key-1")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(oauth.ClientMetadata{
				ClientID: "http://" + r.Host + "/client-metadata.json",
				JWKS:     &oauth.JWKS{Keys: []atcrypto.JWK{jwk}},
			}))
		}))
		defer server.Close()
		clientID := server.URL + "/client-metadata.json"

		t.Run("resolves the key", func(t *testing.T) {
			key, err := NewResolver().ResolveAtprotoKey(context.Background(), clientID, "key-1")
			require.NoError(t, err)
			require.True(t, key.Equal(pub))
		})

		t.Run("unknown kid returns not found", func(t *testing.T) {
			_, err := NewResolver().ResolveAtprotoKey(context.Background(), clientID, "wrong-kid")
			require.ErrorIs(t, err, ErrKeyNotFound)
		})
	})

	t.Run("jwks via jwks_uri resolves the key", func(t *testing.T) {
		jwk, pub := testJWK(t, "key-1")

		var jwksURL string
		mux := http.NewServeMux()
		mux.HandleFunc("/client-metadata.json", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(oauth.ClientMetadata{
				ClientID: "http://" + r.Host + "/client-metadata.json",
				JWKSURI:  &jwksURL,
			}))
		})
		mux.HandleFunc("/jwks.json", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(oauth.JWKS{Keys: []atcrypto.JWK{jwk}}))
		})
		server := httptest.NewServer(mux)
		defer server.Close()
		jwksURL = server.URL + "/jwks.json"

		key, err := NewResolver().ResolveAtprotoKey(
			context.Background(), server.URL+"/client-metadata.json", "key-1",
		)
		require.NoError(t, err)
		require.True(t, key.Equal(pub))
	})

	t.Run("no jwks published returns not found", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(oauth.ClientMetadata{
				ClientID: "http://" + r.Host + "/client-metadata.json",
			}))
		}))
		defer server.Close()

		_, err := NewResolver().ResolveAtprotoKey(
			context.Background(), server.URL+"/client-metadata.json", "key-1",
		)
		require.ErrorIs(t, err, ErrKeyNotFound)
	})
}

func TestResolverRefusesAnotherClientsMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewEncoder(w).Encode(oauth.ClientMetadata{
			ClientID: "https://other.example/client-metadata.json",
		}))
	}))
	defer server.Close()

	_, err := NewResolver().FetchMetadata(t.Context(), server.URL+"/client-metadata.json")
	require.ErrorIs(t, err, ErrClientIDMismatch)
}

// fakeMetadataHost serves client metadata from memory, so it can run in a
// synctest bubble.
type fakeMetadataHost struct {
	// status answers every request; metadata is the body when it is 200.
	status   int
	metadata oauth.ClientMetadata
	fetches  int
	// host is the last host asked for.
	host string
}

func (h *fakeMetadataHost) RoundTrip(req *http.Request) (*http.Response, error) {
	h.fetches++
	h.host = req.URL.Host
	w := httptest.NewRecorder()
	w.WriteHeader(h.status)
	if h.status == http.StatusOK {
		if err := json.NewEncoder(w).Encode(h.metadata); err != nil {
			return nil, err
		}
	}
	return w.Result(), nil
}

func TestResolverCachesMetadata(t *testing.T) {
	const clientID = "https://client.example/client-metadata.json"

	t.Run("for five minutes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			host := &fakeMetadataHost{
				status:   http.StatusOK,
				metadata: oauth.ClientMetadata{ClientID: clientID, Scope: "atproto"},
			}
			r := NewResolver(WithClient(&http.Client{Transport: host}))

			_, err := r.FetchMetadata(t.Context(), clientID)
			require.NoError(t, err)
			host.metadata.Scope = "atproto mcp"
			got, err := r.FetchMetadata(t.Context(), clientID)
			require.NoError(t, err)
			require.Equal(t, "atproto", got.Scope)
			require.Equal(t, 1, host.fetches)

			time.Sleep(5*time.Minute + time.Second)
			got, err = r.FetchMetadata(t.Context(), clientID)
			require.NoError(t, err)
			require.Equal(t, "atproto mcp", got.Scope)
			require.Equal(t, 2, host.fetches)
		})
	})

	t.Run("but not a failed fetch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			host := &fakeMetadataHost{
				status:   http.StatusInternalServerError,
				metadata: oauth.ClientMetadata{ClientID: clientID},
			}
			r := NewResolver(WithClient(&http.Client{Transport: host}))

			_, err := r.FetchMetadata(t.Context(), clientID)
			require.Error(t, err)
			host.status = http.StatusOK
			_, err = r.FetchMetadata(t.Context(), clientID)
			require.NoError(t, err)
			require.Equal(t, 2, host.fetches)
		})
	})
}

// Anyone can name a document for pear to fetch, so what the cache holds is
// bounded in size as well as in number.
func TestResolverBoundsItsCache(t *testing.T) {
	const clientID = "https://client.example/client-metadata.json"

	for name, tt := range map[string]struct {
		padding int
		fetches int
	}{
		"small document":  {100, 1},
		"20 KiB document": {20 << 10, 2},
	} {
		t.Run(name, func(t *testing.T) {
			host := &fakeMetadataHost{
				status: http.StatusOK,
				metadata: oauth.ClientMetadata{
					ClientID: clientID, Scope: strings.Repeat("a", tt.padding),
				},
			}
			r := NewResolver(WithClient(&http.Client{Transport: host}))
			for range 2 {
				got, err := r.FetchMetadata(t.Context(), clientID)
				require.NoError(t, err)
				require.Equal(t, host.metadata.Scope, got.Scope)
			}
			require.Equal(t, tt.fetches, host.fetches)
		})
	}

	t.Run("without the request that named the client", func(t *testing.T) {
		// A form's values are slices of its body, so keeping one keeps it all.
		body := "client_id=" + clientID + "&junk=" + strings.Repeat("a", 1<<10)
		named := body[len("client_id="):][:len(clientID)]
		host := &fakeMetadataHost{
			status: http.StatusOK, metadata: oauth.ClientMetadata{ClientID: clientID},
		}
		r := NewResolver(WithClient(&http.Client{Transport: host}))
		_, err := r.FetchMetadata(t.Context(), named)
		require.NoError(t, err)

		keys := r.metadata.Keys()
		require.Equal(t, []string{clientID}, keys)
		require.False(
			t, unsafe.StringData(named) == unsafe.StringData(keys[0]),
			"the cache holds on to the request's body",
		)
		// A transport keeps the host for as long as its connection is idle.
		require.Equal(t, "client.example", host.host)
		require.False(
			t, unsafe.StringData(named[len("https://"):]) == unsafe.StringData(host.host),
			"an idle connection holds on to the request's body",
		)
	})

	t.Run("at most 200 documents", func(t *testing.T) {
		host := &fakeMetadataHost{status: http.StatusOK}
		r := NewResolver(WithClient(&http.Client{Transport: host}))
		for i := range 201 {
			host.metadata.ClientID = fmt.Sprintf("https://%d.example/client-metadata.json", i)
			_, err := r.FetchMetadata(t.Context(), host.metadata.ClientID)
			require.NoError(t, err)
		}
		require.Equal(t, 200, r.metadata.Len())
	})

	t.Run("expired documents are removed when looked up", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			host := &fakeMetadataHost{
				status: http.StatusOK, metadata: oauth.ClientMetadata{ClientID: clientID},
			}
			r := NewResolver(WithClient(&http.Client{Transport: host}))
			_, err := r.FetchMetadata(t.Context(), clientID)
			require.NoError(t, err)

			time.Sleep(5*time.Minute + time.Second)
			host.status = http.StatusNotFound
			_, err = r.FetchMetadata(t.Context(), clientID)
			require.Error(t, err)
			require.Zero(t, r.metadata.Len())
		})
	})
}

func TestResolverFetchMetadataClientID(t *testing.T) {
	// The documents are served at /doc, and name claimed as their client_id.
	// /moved redirects there.
	var claimed string
	var served int
	mux := http.NewServeMux()
	mux.HandleFunc("/doc", func(w http.ResponseWriter, r *http.Request) {
		served++
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(oauth.ClientMetadata{ClientID: claimed}))
	})
	mux.Handle("/moved", http.RedirectHandler("/doc", http.StatusFound))
	server := httptest.NewServer(mux)
	defer server.Close()

	for _, tc := range []struct {
		name, asked, claimed string
		wantErr              string
	}{
		{name: "matching", asked: "/doc", claimed: "/doc"},
		{
			name: "another client", asked: "/doc", claimed: "https://other.example/doc",
			wantErr: "client_id",
		},
		{name: "missing", asked: "/doc", wantErr: "client_id"},
		{name: "not the same string", asked: "/doc", claimed: "/doc/", wantErr: "client_id"},
		{
			name: "redirected, names URL asked for", asked: "/moved", claimed: "/moved",
			wantErr: "status 302",
		},
		{
			name: "redirected, names URL reached", asked: "/moved", claimed: "/doc",
			wantErr: "status 302",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claimed, served = tc.claimed, 0
			if strings.HasPrefix(claimed, "/") {
				claimed = server.URL + claimed
			}
			metadata, err := NewResolver().FetchMetadata(t.Context(), server.URL+tc.asked)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, metadata)
				if tc.asked == "/moved" {
					require.Zero(t, served, "the redirect target was requested")
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, server.URL+tc.asked, metadata.ClientID)
		})
	}
}

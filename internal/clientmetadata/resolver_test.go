package clientmetadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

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

func TestResolverFollowsNoRedirect(t *testing.T) {
	targetRequested := false
	mux := http.NewServeMux()
	mux.HandleFunc("/client-metadata.json", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/moved.json", http.StatusFound)
	})
	mux.HandleFunc("/moved.json", func(w http.ResponseWriter, r *http.Request) {
		targetRequested = true
		require.NoError(t, json.NewEncoder(w).Encode(oauth.ClientMetadata{
			ClientID: "http://" + r.Host + "/client-metadata.json",
		}))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	_, err := NewResolver().FetchMetadata(t.Context(), server.URL+"/client-metadata.json")
	require.Error(t, err)
	require.False(t, targetRequested)
}

// fakeMetadataHost serves client metadata from memory, so it can run in a
// synctest bubble.
type fakeMetadataHost struct {
	// status answers every request; metadata is the body when it is 200.
	status   int
	metadata oauth.ClientMetadata
	fetches  int
}

func (h *fakeMetadataHost) RoundTrip(*http.Request) (*http.Response, error) {
	h.fetches++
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

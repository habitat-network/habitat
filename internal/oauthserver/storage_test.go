package oauthserver

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
)

func TestGetClient(t *testing.T) {
	store, err := newStore(
		testutil.NewDB(t, Models()),
		nil,
		clientmetadata.NewResolver(),
		keyval_testutil.New(t),
		&fosite.Config{},
	)
	require.NoError(t, err)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Logf("url: %s", r.Host)
		if r.URL.Path == "/client-metadata.json" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, err := fmt.Fprintf(w, `{
					"client_id": "%s"
				}`, "http://"+r.Host+r.URL.Path)
			require.NoError(t, err)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))

	clientId := server.URL + "/client-metadata.json"

	client, err := store.GetClient(context.Background(), clientId)
	require.NoError(t, err)

	require.Equal(t, clientId, client.GetID())
}

// TestGetClientRedirectUriPortNotMatched exercises fosite's own RFC 8252
// §7.3 loopback redirect URI matching (fosite.MatchRedirectURIWithClientRedirectURIs)
// against a localhost dev client whose redirect_uri carries no port. The
// localhost-metadata-synthesis behavior itself is covered by
// clientmetadata.TestResolverFetchMetadataLocalhost.
func TestGetClientRedirectUriPortNotMatched(t *testing.T) {
	store, err := newStore(
		testutil.NewDB(t, Models()),
		nil,
		clientmetadata.NewResolver(),
		keyval_testutil.New(t),
		&fosite.Config{},
	)
	require.NoError(t, err)

	client, err := store.GetClient(
		context.Background(),
		"http://localhost/?redirect_uri="+url.QueryEscape("http://127.0.0.1/callback"),
	)
	require.NoError(t, err)

	matched, err := fosite.MatchRedirectURIWithClientRedirectURIs(
		"http://127.0.0.1:5173/callback",
		client,
	)
	require.NoError(t, err)
	require.Equal(t, "http://127.0.0.1:5173/callback", matched.String())
}

// A pushed authorization request survives the keyval round trip as its form,
// without the client's credentials, and is gone once deleted.
func TestStorePARSessionRoundTrip(t *testing.T) {
	store, err := newStore(
		testutil.NewDB(t, Models()), nil, clientmetadata.NewResolver(), keyval_testutil.New(t),
		&fosite.Config{},
	)
	require.NoError(t, err)
	ctx := t.Context()

	clientID := "http://localhost/?redirect_uri=" + url.QueryEscape("http://127.0.0.1/callback")
	want := url.Values{
		"client_id": {clientID}, "code_challenge": {"challenge"}, "login_hint": {"alice"},
		"redirect_uri": {"http://127.0.0.1:5173/callback"}, "state": {"st"},
	}
	req := fosite.NewAuthorizeRequest()
	req.Form = maps.Clone(want)
	req.Form.Set("client_assertion", "secret")
	req.Form.Set("client_assertion_type", "jwt")
	req.Form.Set("client_secret", "secret")

	require.NoError(t, store.CreatePARSession(ctx, "urn:req:1", req))

	got, err := store.GetPARSession(ctx, "urn:req:1")
	require.NoError(t, err)
	require.Equal(t, clientID, got.GetClient().GetID())
	require.Equal(t, want, got.GetRequestForm())

	require.NoError(t, store.DeletePARSession(ctx, "urn:req:1"))
	_, err = store.GetPARSession(ctx, "urn:req:1")
	require.ErrorIs(t, err, fosite.ErrNotFound)
	// Deleting a request that is gone is not an error.
	require.NoError(t, store.DeletePARSession(ctx, "urn:req:1"))
}

// Requests pushed before their forms were stored can't be opened any more.
func TestStorePARSessionWithoutFormIsExpired(t *testing.T) {
	store, err := newStore(
		testutil.NewDB(t, Models()), nil, clientmetadata.NewResolver(), keyval_testutil.New(t),
		&fosite.Config{},
	)
	require.NoError(t, err)
	require.NoError(t, store.kv.Put(t.Context(), requestEntryKey("urn:req:1"), map[string]string{
		"client_id": "http://localhost", "subject": "did:plc:one", "scopes": "atproto",
	}, time.Minute))

	_, err = store.GetPARSession(t.Context(), "urn:req:1")

	require.ErrorIs(t, err, keyval.ErrNotFound)
}

// A refresh token session survives the keyval round trip with the expiry the
// token endpoint reads back, records the connected app, and is gone once
// rotated.
func TestStoreRefreshTokenSessionRoundTrip(t *testing.T) {
	store, err := newStore(
		testutil.NewDB(t, Models()), nil, clientmetadata.NewResolver(), keyval_testutil.New(t),
		&fosite.Config{},
	)
	require.NoError(t, err)
	ctx := t.Context()

	clientID := "http://localhost/?redirect_uri=" + url.QueryEscape("http://127.0.0.1/callback")
	client, err := store.GetClient(ctx, clientID)
	require.NoError(t, err)
	expiresAt := time.Now().Add(time.Hour).Truncate(time.Second)
	sess := newSession()
	sess.SetSubject("did:plc:one")
	sess.SetExpiresAt(fosite.RefreshToken, expiresAt)
	req := &fosite.Request{
		Client: client, Session: sess, GrantedScope: fosite.Arguments{"a", "b"},
	}

	require.NoError(t, store.CreateRefreshTokenSession(ctx, "rt-sig", "at-sig", req))

	got, err := store.GetRefreshTokenSession(ctx, "rt-sig", nil)
	require.NoError(t, err)
	require.Equal(t, "did:plc:one", got.GetSession().GetSubject())
	require.Equal(t, fosite.Arguments{"a", "b"}, got.GetGrantedScopes())
	require.WithinDuration(
		t, expiresAt, got.GetSession().GetExpiresAt(fosite.RefreshToken), time.Second,
	)

	require.NoError(t, store.RotateRefreshToken(ctx, "request-id", "rt-sig"))
	_, err = store.GetRefreshTokenSession(ctx, "rt-sig", nil)
	require.ErrorIs(t, err, fosite.ErrNotFound)
}

// A refresh token session past its expiry reads as missing.
func TestStoreRefreshTokenSessionExpired(t *testing.T) {
	store, err := newStore(
		testutil.NewDB(t, Models()), nil, clientmetadata.NewResolver(), keyval_testutil.New(t),
		&fosite.Config{},
	)
	require.NoError(t, err)
	ctx := t.Context()

	clientID := "http://localhost/?redirect_uri=" + url.QueryEscape("http://127.0.0.1/callback")
	client, err := store.GetClient(ctx, clientID)
	require.NoError(t, err)
	sess := newSession()
	sess.SetSubject("did:plc:one")
	sess.SetExpiresAt(fosite.RefreshToken, time.Now().Add(-time.Minute))
	req := &fosite.Request{Client: client, Session: sess}
	require.NoError(t, store.CreateRefreshTokenSession(ctx, "rt-sig", "at-sig", req))

	_, err = store.GetRefreshTokenSession(ctx, "rt-sig", nil)
	require.ErrorIs(t, err, fosite.ErrNotFound)
}

// A stored session granted a scope its client has since stopped registering
// refreshes with that scope dropped; a scope the client still registers stays.
func TestDropRetiredScopes(t *testing.T) {
	scopes := []string{"atproto", "transition:generic", "space:*?authority=*&action=read"}

	narrowed := emptyRegisteredClient(t)
	require.Equal(t,
		[]string{"atproto", "space:*?authority=*&action=read"},
		dropRetiredScopes(narrowed, scopes))

	still := clientFromMetadata(&oauth.ClientMetadata{Scope: "atproto transition:generic"})
	require.Equal(t, scopes, dropRetiredScopes(still, scopes))
}

// A marker is there for as long as what it refuses can be.
func TestMarkersOutliveWhatTheyRefuse(t *testing.T) {
	o := newTestServer(t)
	o.config.AuthorizeCodeLifespan = 2 * time.Hour
	o.config.RefreshTokenLifespan = 90 * 24 * time.Hour
	advance := moveClock(o)
	lasts := map[string]time.Duration{}
	o.storage.kv = hookedStore{o.storage.kv, func(_, key string, ttl time.Duration) error {
		if ttl != 0 {
			kind, _, _ := strings.Cut(key, "/")
			lasts[kind] = ttl
		}
		return nil
	}}
	clientID, tokens := signInTokens(t, o)
	requestTokens(t, o, refreshForm(clientID, tokens.Refresh))
	advance(pastGrace)
	requireInvalidGrant(t, o, refreshForm(clientID, tokens.Refresh), refreshWasUsed)

	require.Greater(t, lasts["code-used"], o.config.AuthorizeCodeLifespan)
	require.Greater(t, lasts["refresh-used"], o.config.RefreshTokenLifespan)
	// A refresh in progress may write its token after the family is revoked.
	require.Greater(t, lasts["revoked"], o.config.RefreshTokenLifespan+time.Minute)
}

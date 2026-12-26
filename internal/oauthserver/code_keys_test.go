package oauthserver

import (
	"net/url"
	"testing"
	"time"

	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/db/testutil"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
)

// Codes and pending requests are kept apart: neither can be read or
// deleted under the other's key.
func TestStoreKeepsCodesAndRequestsApart(t *testing.T) {
	ctx := t.Context()
	store, err := newStore(
		testutil.NewDB(t, Models()), nil, clientmetadata.NewResolver(), keyval_testutil.New(t),
		&fosite.Config{},
	)
	require.NoError(t, err)
	clientID := "http://localhost/?redirect_uri=" + url.QueryEscape("http://127.0.0.1/callback")
	client, err := store.GetClient(ctx, clientID)
	require.NoError(t, err)
	const key = "same-key"

	sess := newSession()
	sess.SetSubject("did:plc:code")
	code := &fosite.Request{Client: client, Session: sess}
	sess.SetExpiresAt(fosite.AuthorizeCode, time.Now().Add(time.Minute))
	require.NoError(t, store.CreateAuthorizeCodeSession(ctx, key, code))
	_, err = store.GetPARSession(ctx, key)
	require.ErrorIs(t, err, fosite.ErrNotFound)
	require.NoError(t, store.DeletePARSession(ctx, key))
	got, err := store.GetAuthorizeCodeSession(ctx, key, nil)
	require.NoError(t, err)
	require.Equal(t, "did:plc:code", got.GetSession().GetSubject())
	require.NoError(t, store.InvalidateAuthorizeCodeSession(ctx, key))

	// The used code above is still known by its key.
	const otherKey = "other-key"
	request := fosite.NewAuthorizeRequest()
	request.Form.Set("client_id", clientID)
	require.NoError(t, store.CreatePARSession(ctx, otherKey, request))
	_, err = store.GetAuthorizeCodeSession(ctx, otherKey, nil)
	require.ErrorIs(t, err, fosite.ErrNotFound)
	_, err = store.GetPKCERequestSession(ctx, otherKey, nil)
	require.ErrorIs(t, err, fosite.ErrNotFound)
	require.NoError(t, store.InvalidateAuthorizeCodeSession(ctx, otherKey))
	_, err = store.GetPARSession(ctx, otherKey)
	require.NoError(t, err)
}

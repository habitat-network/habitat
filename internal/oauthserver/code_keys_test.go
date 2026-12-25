package oauthserver

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/db/testutil"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
)

// An authorization code names no request: the authorization endpoint can't
// find it, and it stays for whoever approved it.
func TestAuthorizationCodeIsNotARequest(t *testing.T) {
	f := newBrowserFixture(t)
	b := newTestBrowser(t, f.srv)
	flow := f.newFlow("state-aaaa")
	page := b.get(f.par(t, flow))
	approved := b.inertiaPostJSON(
		"/oauth/consent", map[string]any{"request": requestOf(t, page.url)},
	)
	loc, err := url.Parse(approved.header.Get("X-Inertia-Location"))
	require.NoError(t, err)
	code := loc.Query().Get("code")
	require.NotEmpty(t, code, approved.body)
	signature := code[strings.LastIndex(code, ".")+1:]

	for _, uri := range []string{signature, "code/" + signature} {
		res := b.step("/oauth/authorize?" + url.Values{
			"request_uri": {uri}, "disambiguation": {"did:web:another.example.com"},
		}.Encode())
		// Not fatal, so that a failure also shows whose token comes out.
		if res.status != 400 {
			t.Errorf("request_uri %q: status %d, want 400", uri, res.status)
		}
	}

	info, ok, err := f.o.ValidateRaw(t.Context(), f.exchange(t, flow, code).AccessToken)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "did:web:example.did.com", info.Subject.String())
}

// Codes and pending requests are kept apart: neither can be read, changed or
// deleted under the other's key.
func TestStoreKeepsCodesAndRequestsApart(t *testing.T) {
	ctx := t.Context()
	store, err := newStore(
		testutil.NewDB(t, Models()), nil, clientmetadata.NewResolver(), keyval_testutil.New(t),
	)
	require.NoError(t, err)
	client, err := store.GetClient(ctx,
		"http://localhost/?redirect_uri="+url.QueryEscape("http://127.0.0.1/callback"))
	require.NoError(t, err)
	const key = "same-key"

	code := &fosite.Request{Client: client, Session: &session{Subject: "did:plc:code"}}
	code.Session.SetExpiresAt(fosite.AuthorizeCode, time.Now().Add(time.Minute))
	require.NoError(t, store.CreateAuthorizeCodeSession(ctx, key, code))
	_, err = store.GetPARSession(ctx, key)
	require.ErrorIs(t, err, fosite.ErrNotFound)
	require.NoError(t, store.UpdatePARSessionSubject(ctx, key, "did:plc:other"))
	require.NoError(t, store.DeletePARSession(ctx, key))
	got, err := store.GetAuthorizeCodeSession(ctx, key, nil)
	require.NoError(t, err)
	require.Equal(t, "did:plc:code", got.GetSession().GetSubject())
	require.NoError(t, store.InvalidateAuthorizeCodeSession(ctx, key))

	request := fosite.NewAuthorizeRequest()
	request.Client = client
	request.Session = &session{Subject: "did:plc:request"}
	require.NoError(t, store.CreatePARSession(ctx, key, request))
	_, err = store.GetAuthorizeCodeSession(ctx, key, nil)
	require.ErrorIs(t, err, fosite.ErrNotFound)
	_, err = store.GetPKCERequestSession(ctx, key, nil)
	require.ErrorIs(t, err, fosite.ErrNotFound)
	require.NoError(t, store.InvalidateAuthorizeCodeSession(ctx, key))
	_, err = store.GetPARSession(ctx, key)
	require.NoError(t, err)
}

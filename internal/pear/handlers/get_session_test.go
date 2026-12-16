package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/forwarding"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	sessionhandler "github.com/habitat-network/habitat/internal/pear/handlers/session"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

func TestServer_GetSession(t *testing.T) {
	t.Run("returns the session for a hive-hosted identity", func(t *testing.T) {
		db := pear_testutil.NewPearDB(t)
		h, err := hive.NewHive("example.com", "pear.example.com", db)
		require.NoError(t, err)
		ident, err := h.MintIdentity(t.Context(), "alice", "org")
		require.NoError(t, err)

		ts := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(db),
			handlers_testutil.WithHive(h),
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth,
				&authntest.Verifier{Caller: authn.Account{DID: ident.DID}},
			),
		)

		req := httptest.NewRequest(
			http.MethodGet,
			"/xrpc/com.atproto.server.getSession",
			http.NoBody,
		)
		w := httptest.NewRecorder()
		sessionhandler.GetSession(ts.Services, w, req)

		require.Equal(t, http.StatusOK, w.Code)
		var out atproto.ServerGetSession_Output
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Equal(t, ident.DID.String(), out.Did)
		require.Equal(t, ident.Handle.String(), out.Handle)
	})

	t.Run("returns 401 for an unauthenticated request", func(t *testing.T) {
		ts := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth,
				&authntest.Verifier{Err: authn.ErrInvalidToken},
			),
		)

		req := httptest.NewRequest(
			http.MethodGet,
			"/xrpc/com.atproto.server.getSession",
			http.NoBody,
		)
		w := httptest.NewRecorder()
		sessionhandler.GetSession(ts.Services, w, req)

		require.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("a group session is the group's", func(t *testing.T) {
		db := pear_testutil.NewPearDB(t)
		h, err := hive.NewHive("example.com", "pear.example.com", db)
		require.NoError(t, err)
		group, err := h.MintIdentity(t.Context(), "club", "org")
		require.NoError(t, err)

		ts := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(db),
			handlers_testutil.WithHive(h),
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth,
				&authntest.Verifier{
					Caller: authn.GroupSession{Group: group.DID, Authorizer: "did:plc:alice"},
				},
			),
		)
		w := httptest.NewRecorder()
		sessionhandler.GetSession(ts.Services, w, httptest.NewRequest(
			http.MethodGet, "/xrpc/com.atproto.server.getSession", http.NoBody,
		))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out atproto.ServerGetSession_Output
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Equal(t, group.DID.String(), out.Did)
	})

	t.Run("service auth is not taken", func(t *testing.T) {
		ts := handlers_testutil.NewTestServer(t, handlers_testutil.WithVerifier(
			authn.ValidatorMethodServiceAuth,
			&authntest.Verifier{Caller: authn.Service{DID: "did:plc:alice"}},
		))
		w := httptest.NewRecorder()
		sessionhandler.GetSession(ts.Services, w, httptest.NewRequest(
			http.MethodGet, "/xrpc/com.atproto.server.getSession", http.NoBody,
		))
		require.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("forwards remote identities to their real PDS", func(t *testing.T) {
		const remoteDIDStr = "did:plc:remote"
		fakePDS := httptest.NewServer(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "/xrpc/com.atproto.server.getSession", r.URL.Path)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(
					[]byte(`{"did":"` + remoteDIDStr + `","handle":"carol.example.com"}`),
				)
			}),
		)
		t.Cleanup(fakePDS.Close)
		remoteDID := syntax.DID(remoteDIDStr)

		fwd := forwarding.NewPDSForwarding(
			authntest.AuthenticatesAs(authn.Account{DID: remoteDID}),
			pdsoauth.NewDummyClientFactory(fakePDS.URL),
			pdsoauth.NewDummyDirectory(fakePDS.URL),
			fakePDS.Client(),
		)
		ts := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth,
				&authntest.Verifier{Caller: authn.Account{DID: remoteDID}},
			),
			handlers_testutil.WithPDSForwarding(fwd),
		)

		req := httptest.NewRequest(
			http.MethodGet,
			"/xrpc/com.atproto.server.getSession",
			http.NoBody,
		)
		w := httptest.NewRecorder()
		sessionhandler.GetSession(ts.Services, w, req)

		require.Equal(t, http.StatusOK, w.Code)
		require.JSONEq(
			t,
			`{"did":"`+remoteDIDStr+`","handle":"carol.example.com"}`,
			w.Body.String(),
		)
	})
}

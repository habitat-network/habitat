package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

func TestCallerAccount(t *testing.T) {
	call := func(verifier *authntest.Verifier) (syntax.DID, bool, int) {
		ts := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, verifier))
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		did, ok := handlers.CallerAccount(ts.Services, w, r, handlers.AccountMethods...)
		return did, ok, w.Code
	}

	t.Run("an account is its own DID", func(t *testing.T) {
		did, ok, _ := call(&authntest.Verifier{Caller: authn.Account{DID: owner}})
		require.True(t, ok)
		require.Equal(t, owner, did)
	})

	t.Run("a refused credential is unauthorized", func(t *testing.T) {
		_, ok, code := call(&authntest.Verifier{Err: authn.ErrInvalidCredential})
		require.False(t, ok)
		require.Equal(t, http.StatusUnauthorized, code)
	})

	t.Run("a caller with no account is unauthorized", func(t *testing.T) {
		_, ok, code := call(&authntest.Verifier{Caller: authn.SpaceCredential{}})
		require.False(t, ok)
		require.Equal(t, http.StatusUnauthorized, code)
	})
}

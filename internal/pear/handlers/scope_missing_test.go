package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_NamesAMissingScope checks that a session refused for what its
// token was not granted is told that, not that the space is gone.
func TestServer_NamesAMissingScope(t *testing.T) {
	sessions := authntest.AuthenticatesAsScoped(authn.Account{
		DID: owner, Scopes: scope.Granted([]string{"atproto"}, owner),
	})
	scopeMissing := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		var body atclient.ErrorBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, "ScopeMissingError", body.Name)
	}

	t.Run("asking about a space", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		caller, err := sessions.Authenticate(r, authn.ValidatorMethodOAuth)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		handlers.Fail(w, r, caller.DelegateRead(
			t.Context(), habitat_syntax.ConstructSpaceURI(org, groupTp, "any"),
		))
		scopeMissing(t, w)
	})

	t.Run("creating a space", func(t *testing.T) {
		ts := handlers_testutil.NewTestServer(t)
		ts.Services.Authenticator = sessions
		w := httptest.NewRecorder()
		spacehandler.CreateSpace(ts.Services, w, httptest.NewRequest(
			http.MethodPost, "/", strings.NewReader(`{
				"spaceType": "`+groupTp.String()+`",
				"policy": {"$type": "com.atproto.memberspace.policy"}
			}`),
		))
		scopeMissing(t, w)
	})
}

package llm_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	llmhandler "github.com/habitat-network/habitat/internal/pear/handlers/llm"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

func TestServer_LlmAuthenticationErrors(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	do := func(server *handlers_testutil.TestServer, method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		server.Server.ServeHTTP(w, req)
		return w.Code
	}

	t.Run("rejects an invalid org in the path", func(t *testing.T) {
		code := do(ts, http.MethodGet, "/llm/not-a-did/v1/models", "")
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects a non-member", func(t *testing.T) {
		aliceTS := handlers_testutil.NewTestServerAs(t, ts, alice, authn.ValidatorMethodServiceAuth)
		code := do(aliceTS, http.MethodGet, "/llm/"+orgDID+"/v1/models", "")
		require.Equal(t, http.StatusForbidden, code)
	})

	t.Run("rejects a malformed completion body", func(t *testing.T) {
		code := do(
			ts, http.MethodPost, "/llm/"+orgDID+"/v1/chat/completions", "{not json",
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_LlmUpdateConnectionNotFound(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	var out struct{}
	code := client.Procedure(
		ts.Handler(llmhandler.UpdateConnection),
		habitat.NetworkHabitatLlmUpdateConnectionInput{Org: orgDID, Id: "missing"},
		&out,
	)
	require.Equal(t, http.StatusBadRequest, code)
}

func TestServer_LlmUpdateRequiresAnID(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	t.Run("llm update requires an id", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, admin)
		orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
		var out struct{}
		code := client.Procedure(
			ts.Handler(llmhandler.UpdateConnection),
			habitat.NetworkHabitatLlmUpdateConnectionInput{Org: orgDID},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

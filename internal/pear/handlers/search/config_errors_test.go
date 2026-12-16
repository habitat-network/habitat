package search_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	searchhandler "github.com/habitat-network/habitat/internal/pear/handlers/search"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

func TestServer_SearchCollectionsBadInput(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	var none struct{}

	t.Run("rejects an invalid org", func(t *testing.T) {
		require.Equal(t, http.StatusBadRequest, client.Query(
			ts.Handler(searchhandler.ListCollections), url.Values{"org": {"nope"}}, &none,
		))
		require.Equal(t, http.StatusBadRequest, client.Procedure(
			ts.Handler(searchhandler.AddCollection),
			habitat.NetworkHabitatSearchAddCollectionInput{
				Org:        "nope",
				Collection: "com.example.post",
			},
			&none,
		))
		require.Equal(t, http.StatusBadRequest, client.Procedure(
			ts.Handler(searchhandler.RemoveCollection),
			habitat.NetworkHabitatSearchRemoveCollectionInput{
				Org: "nope", Collection: "com.example.post",
			},
			&none,
		))
	})

	t.Run("rejects a malformed body", func(t *testing.T) {
		for _, fn := range []http.HandlerFunc{
			ts.Handler(searchhandler.AddCollection),
			ts.Handler(searchhandler.RemoveCollection),
		} {
			w := httptest.NewRecorder()
			fn(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{not json")))
			require.Equal(t, http.StatusBadRequest, w.Code)
		}
	})
}

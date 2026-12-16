package space_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/api/habitat"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

func TestServer_GetDelegationToken(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewOAuthServer(t, owner)
	space := handlers_testutil.NewSpace(t, ts, docsTp, "delegation")

	var out comatproto.ComAtprotoSpaceGetDelegationTokenOutput
	code := client.Query(
		ts.Handler(spacehandler.GetDelegationToken),
		url.Values{"space": {space.String()}},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	require.NotEmpty(t, out.Token)

	code = client.Query(
		ts.Handler(spacehandler.GetDelegationToken),
		url.Values{"space": {"not-a-space"}},
		&struct{}{},
	)
	require.Equal(t, http.StatusBadRequest, code)
}

func TestServer_GetBlobErrors(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, owner)
	space := handlers_testutil.NewSpace(t, ts, docsTp, "blob-errors")
	otherSpace := handlers_testutil.NewSpace(t, ts, docsTp, "blob-errors-other")
	client := httpx_testutil.NewTestXRPCClient(t)

	upReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("blob"))
	upW := httptest.NewRecorder()
	spacehandler.UploadBlob(ts.Services, upW, upReq)
	require.Equal(t, http.StatusOK, upW.Code)
	var uploaded habitat.NetworkHabitatRepoUploadBlobOutput
	require.NoError(t, json.NewDecoder(upW.Body).Decode(&uploaded))

	t.Run("rejects a malformed cid", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(spacehandler.GetBlob),
			url.Values{"space": {space.String()}, "cid": {"not-a-cid"}},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects a blob the space does not reference", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(spacehandler.GetBlob),
			url.Values{"space": {otherSpace.String()}, "cid": {uploaded.Cid}},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

func TestServer_GetRecordErrors(t *testing.T) {
	ts := handlers_testutil.NewOAuthServer(t, owner)
	space := handlers_testutil.NewSpace(t, ts, docsTp, "record-errors")
	client := httpx_testutil.NewTestXRPCClient(t)

	t.Run("rejects a malformed rkey", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(spacehandler.GetRecord),
			url.Values{
				"space":      {space.String()},
				"repo":       {org.String()},
				"collection": {docsTp.String()},
				"rkey":       {"not a rkey!"},
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("missing record is not found", func(t *testing.T) {
		var out struct{}
		code := client.Query(
			ts.Handler(spacehandler.GetRecord),
			url.Values{
				"space":      {space.String()},
				"repo":       {org.String()},
				"collection": {docsTp.String()},
				"rkey":       {"missing"},
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}

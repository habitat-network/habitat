package jobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/db/testutil"
)

// TestUIServesJobs checks that River UI serves its page and lists a queued
// job, and refuses a cross-origin write.
func TestUIServesJobs(t *testing.T) {
	ctx := t.Context()
	gdb := testutil.NewDB(t)
	require.NoError(t, Migrate(ctx, gdb))
	q, err := New(gdb)
	require.NoError(t, err)
	AddWorker(q, &pingWorker{worked: make(chan string, 10)})
	_, err = q.Insert(ctx, pingArgs{Name: "listed"}, nil)
	require.NoError(t, err)

	ui, err := NewUI(q, "/riverui", slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- ui.Run(runCtx) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-done, context.Canceled)
	})

	mux := http.NewServeMux()
	mux.Handle("/riverui/", ui)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	res, err := http.Get(srv.URL + "/riverui/")
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Contains(t, res.Header.Get("Content-Type"), "text/html")

	res, err = http.Get(srv.URL + "/riverui/api/jobs?state=available")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode)
	var list struct {
		Data []struct {
			Kind string `json:"kind"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&list))
	require.NoError(t, res.Body.Close())
	require.Len(t, list.Data, 1)
	require.Equal(t, pingArgs{}.Kind(), list.Data[0].Kind)

	req, err := http.NewRequest(
		http.MethodPost, srv.URL+"/riverui/api/jobs/cancel", strings.NewReader(`{"ids":["1"]}`),
	)
	require.NoError(t, err)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	require.Equal(t, http.StatusForbidden, res.StatusCode)
}

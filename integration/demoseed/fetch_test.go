package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFetchDownloadsOnlyMissing(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte("body of " + r.URL.Path))
	}))
	defer srv.Close()

	cache := t.TempDir()
	have := filepath.Join(cache, "slack", "a", "have.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(have), 0o755))
	require.NoError(t, os.WriteFile(have, []byte("cached"), 0o600))

	paths := []string{"slack/a/have.json", "jira/deep/er/missing.json"}
	require.NoError(t, Fetch(t.Context(), srv.Client(), srv.URL+"/base", cache, paths))

	require.EqualValues(t, 1, requests.Load())
	got, err := os.ReadFile(have)
	require.NoError(t, err)
	require.Equal(t, "cached", string(got))
	got, err = os.ReadFile(filepath.Join(cache, "jira", "deep", "er", "missing.json"))
	require.NoError(t, err)
	require.Equal(t, "body of /base/jira/deep/er/missing.json", string(got))

	// Nothing but the two documents is left behind (no temp files).
	entries, err := os.ReadDir(filepath.Join(cache, "jira", "deep", "er"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestFetchReportsHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	cache := t.TempDir()
	err := Fetch(t.Context(), srv.Client(), srv.URL, cache, []string{"slack/a/gone.json"})
	require.ErrorContains(t, err, "slack/a/gone.json")
	require.ErrorContains(t, err, "404")
	require.NoFileExists(t, filepath.Join(cache, "slack", "a", "gone.json"))
}

func TestFetchRejectsPathsOutsideTheCache(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	err := Fetch(t.Context(), srv.Client(), srv.URL, t.TempDir(), []string{"../escape.json"})
	require.ErrorContains(t, err, "../escape.json")
}

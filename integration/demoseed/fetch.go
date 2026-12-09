package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
)

// DatasetBaseURL is where the manifest's document paths are fetched from:
// EnterpriseRAG-Bench's sources at the commit ragbench also pins. The
// dataset asks to be kept out of training corpora, so its documents are
// downloaded into a cache and never committed.
const DatasetBaseURL = "https://raw.githubusercontent.com/onyx-dot-app/EnterpriseRAG-Bench/d36685e273713975ee20299bbf1ab64165575b3c/generated_data/sources"

// Fetch makes sure every path exists under cacheDir, downloading the missing
// ones from baseURL + "/" + path. Paths use forward slashes and stay inside
// cacheDir.
func Fetch(ctx context.Context, hc *http.Client, baseURL, cacheDir string, paths []string) error {
	for _, p := range paths {
		if !filepath.IsLocal(filepath.FromSlash(p)) {
			return fmt.Errorf("document path %q must be relative and inside the dataset", p)
		}
		dest := filepath.Join(cacheDir, filepath.FromSlash(p))
		_, err := os.Stat(dest)
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := download(ctx, hc, baseURL+"/"+p, dest); err != nil {
			return fmt.Errorf("fetching %s: %w", p, err)
		}
	}
	return nil
}

// download writes to a temp file and renames it into place, so an
// interrupted download is never mistaken for a cached document.
func download(ctx context.Context, hc *http.Client, url, dest string) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".download-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := io.Copy(tmp, resp.Body); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}

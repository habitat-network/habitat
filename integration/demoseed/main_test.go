package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// noNetwork fails the test if anything is sent.
type noNetwork struct{ t *testing.T }

func (n noNetwork) RoundTrip(r *http.Request) (*http.Response, error) {
	n.t.Errorf("unexpected network request: %s %s", r.Method, r.URL)
	return nil, http.ErrUseLastResponse
}

func TestDryRunPrintsPlan(t *testing.T) {
	var out strings.Builder
	hc := &http.Client{Transport: noNetwork{t}}
	err := run(t.Context(),
		[]string{"-dry-run", "-manifest", "testdata/tiny.yaml", "-cache", "testdata"}, &out, hc)
	require.NoError(t, err)
	require.Contains(t, out.String(), "network.habitat.demo.slack.channel/C01PRIV")
	require.Contains(t, out.String(), "7 spaces")
	require.Regexp(t, `C01PRIV\s+2 members, 0 relations, 2 records`, out.String())
	require.Regexp(t, `sharedFile/F2\s+0 members, 4 relations, 1 records`, out.String())
}

func TestRunRequiresPearAndOrg(t *testing.T) {
	var out strings.Builder
	hc := &http.Client{Transport: noNetwork{t}}
	err := run(t.Context(),
		[]string{"-manifest", "testdata/tiny.yaml", "-cache", "testdata"}, &out, hc)
	require.ErrorContains(t, err, "-pear")
	require.ErrorContains(t, err, "-org")
}

func TestRunReportsManifestErrorsBeforeAnythingElse(t *testing.T) {
	var out strings.Builder
	hc := &http.Client{Transport: noNetwork{t}}
	err := run(t.Context(), []string{
		"-pear", "https://pear.invalid", "-org", "did:web:acme.test",
		"-manifest", "testdata/missing.yaml", "-cache", "testdata",
	}, &out, hc)
	require.ErrorContains(t, err, "missing.yaml")
}

func TestEmbeddedManifestIsValid(t *testing.T) {
	m, err := Parse(defaultManifest)
	require.NoError(t, err)
	require.NotEmpty(t, m.Teams)
}

func TestDocumentPaths(t *testing.T) {
	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	require.Equal(t, []string{
		"slack/priv/1700000001-a.json",
		"slack/pub/1700000002-b.json",
		"google_drive/shared_drives/eng/f1.json",
		"google_drive/shared_drives/eng/f2.json",
		"jira/internal-support/INT-1-x.json",
	}, m.DocumentPaths())
}

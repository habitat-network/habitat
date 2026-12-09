package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestThreadRecord(t *testing.T) {
	r, err := ThreadRecord("testdata/sources/slack/priv/1700000001-a.json")
	require.NoError(t, err)
	require.Equal(t, "network.habitat.demo.slack.channel.thread", r.Collection)
	require.Equal(t, "1700000001", r.RKey)
	require.Equal(t, "network.habitat.demo.slack.channel.thread", r.Value["$type"])
	require.Equal(t, "1700000001", r.Value["threadTs"])
	require.Equal(t, "1700000040", r.Value["lastMessageTs"])
	require.Equal(t, []any{"ava", "maria"}, r.Value["participants"])
	require.Contains(t, r.Value["text"], "canary")
	require.NotContains(t, r.Value, "channel")
	require.NotContains(t, r.Value, "dataset_doc_uuid")
}

func TestFileRecordUsesManifestID(t *testing.T) {
	r, err := FileRecord("testdata/sources/google_drive/shared_drives/eng/f1.json", "F1")
	require.NoError(t, err)
	require.Equal(t, "network.habitat.demo.gdrive.file", r.Collection)
	require.Equal(t, "F1", r.RKey)
	require.Equal(t, "network.habitat.demo.gdrive.file", r.Value["$type"])
	require.Contains(t, r.Value, "lastModified")
	require.Equal(t, "doc", r.Value["docType"])
	require.Equal(t, []any{"jira://INT-1"}, r.Value["linkedArtifacts"])
	require.NotContains(t, r.Value, "team")
}

func TestFileRecordOmitsAbsentOptionalFields(t *testing.T) {
	r, err := FileRecord("testdata/sources/google_drive/shared_drives/eng/f2.json", "F2")
	require.NoError(t, err)
	require.NotContains(t, r.Value, "tags")
	require.NotContains(t, r.Value, "status")
}

func TestIssueRecord(t *testing.T) {
	r, err := IssueRecord("testdata/sources/jira/internal-support/INT-1-x.json")
	require.NoError(t, err)
	require.Equal(t, "network.habitat.demo.jira.issue", r.Collection)
	require.Equal(t, "INT-1", r.RKey)
	require.Equal(t, "Bug", r.Value["issueType"])
	require.Equal(t, []any{"INT-2"}, r.Value["linkedIssues"])
	require.NotContains(t, r.Value, "comments")
}

func writeTemp(t *testing.T, name string, doc map[string]any) string {
	t.Helper()
	data, err := json.Marshal(doc)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func TestMissingRequiredField(t *testing.T) {
	path := writeTemp(t, "no-ts.json", map[string]any{"text": "hello"})
	_, err := ThreadRecord(path)
	require.ErrorContains(t, err, "thread_ts")
	require.ErrorContains(t, err, filepath.Base(path))

	path = writeTemp(t, "no-key.json", map[string]any{"summary": "hello"})
	_, err = IssueRecord(path)
	require.ErrorContains(t, err, `"key"`)
	require.ErrorContains(t, err, filepath.Base(path))
}

func TestWrongFieldTypeNamesTheFile(t *testing.T) {
	path := writeTemp(t, "bad.json", map[string]any{"thread_ts": 17, "text": "hello"})
	_, err := ThreadRecord(path)
	require.ErrorContains(t, err, "thread_ts")
	require.ErrorContains(t, err, "bad.json")
}

func TestInvalidRecordKey(t *testing.T) {
	path := writeTemp(t, "bad-key.json", map[string]any{"key": "INT 1", "summary": "hello"})
	_, err := IssueRecord(path)
	require.ErrorContains(t, err, "not a valid record key")
	require.ErrorContains(t, err, "bad-key.json")
}

func TestRecordTooLarge(t *testing.T) {
	path := writeTemp(t, "big.json", map[string]any{
		"title":   "big",
		"content": strings.Repeat("x", 1<<20+1),
	})
	_, err := FileRecord(path, "BIG")
	require.ErrorContains(t, err, "1 MB")
	require.ErrorContains(t, err, "big.json")
}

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

// The benchmark does not always call a document's body "text" or "content":
// each document names its body fields in content_field_names.
func TestBodyComesFromContentFieldNames(t *testing.T) {
	path := writeTemp(t, "messages.json", map[string]any{
		"thread_ts":           "1700000009",
		"messages":            "ava: hello\nmaria: hi",
		"content_field_names": []string{"messages"},
	})
	r, err := ThreadRecord(path)
	require.NoError(t, err)
	require.Equal(t, "ava: hello\nmaria: hi", r.Value["text"])
	require.NotContains(t, r.Value, "messages")

	path = writeTemp(t, "body.json", map[string]any{
		"title":               "A doc",
		"body":                "The body.",
		"content_field_names": []string{"body"},
	})
	r, err = FileRecord(path, "B1")
	require.NoError(t, err)
	require.Equal(t, "The body.", r.Value["content"])
}

func TestBodyJoinsSeveralContentFields(t *testing.T) {
	path := writeTemp(t, "sheet.json", map[string]any{
		"title":               "A sheet",
		"summary":             "Budget for next year.",
		"rows":                []any{"q1,10", map[string]any{"q": "q2", "n": 12}},
		"content_field_names": []string{"summary", "rows", "absent"},
	})
	r, err := FileRecord(path, "S1")
	require.NoError(t, err)
	require.Equal(t,
		"summary:\nBudget for next year.\n\nrows:\nq1,10\n{\"n\":12,\"q\":\"q2\"}",
		r.Value["content"])
}

func TestBodyMissingEverywhere(t *testing.T) {
	path := writeTemp(t, "empty.json", map[string]any{
		"title": "A doc", "content_field_names": []string{"body"},
	})
	_, err := FileRecord(path, "E1")
	require.ErrorContains(t, err, `"content"`)
	require.ErrorContains(t, err, "empty.json")
}

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

const (
	CollectionThread = "network.habitat.demo.slack.channel.thread"
	CollectionFile   = "network.habitat.demo.gdrive.file"
	CollectionIssue  = "network.habitat.demo.jira.issue"
)

// maxRecordBytes is the largest JSON-encoded record the seeder will write.
const maxRecordBytes = 1 << 20

// Record is one record to write into a space.
type Record struct {
	Collection string
	RKey       string
	Value      map[string]any // includes "$type"
}

type fieldKind int

const (
	kindString fieldKind = iota
	kindStrings
	// kindBody is a document's text. The benchmark usually keeps it under
	// the field's own name, but each document names its body fields in
	// content_field_names, and some use other names or several fields.
	kindBody
)

// field maps one field of a benchmark document to a record field. Source
// fields with no entry are dropped.
type field struct {
	source   string
	record   string
	kind     fieldKind
	required bool
}

var threadFields = []field{
	{"thread_ts", "threadTs", kindString, true},
	{"first_message_ts", "firstMessageTs", kindString, false},
	{"last_message_ts", "lastMessageTs", kindString, false},
	{"participants", "participants", kindStrings, false},
	{"text", "text", kindBody, true},
}

var fileFields = []field{
	{"title", "title", kindString, true},
	{"owner", "owner", kindString, false},
	{"doc_type", "docType", kindString, false},
	{"path", "path", kindString, false},
	{"created_at", "createdAt", kindString, false},
	{"last_modified", "lastModified", kindString, false},
	{"collaborators", "collaborators", kindStrings, false},
	{"status", "status", kindString, false},
	{"tags", "tags", kindStrings, false},
	{"linked_artifacts", "linkedArtifacts", kindStrings, false},
	{"content", "content", kindBody, true},
}

var issueFields = []field{
	{"key", "key", kindString, true},
	{"issue_type", "issueType", kindString, false},
	{"summary", "summary", kindString, true},
	{"description", "description", kindString, false},
	{"status", "status", kindString, false},
	{"priority", "priority", kindString, false},
	{"severity", "severity", kindString, false},
	{"created_at", "createdAt", kindString, false},
	{"updated_at", "updatedAt", kindString, false},
	{"reporter", "reporter", kindString, false},
	{"assignee", "assignee", kindString, false},
	{"components", "components", kindStrings, false},
	{"labels", "labels", kindStrings, false},
	{"linked_issues", "linkedIssues", kindStrings, false},
}

// ThreadRecord reads a benchmark Slack thread file. The record key is the
// thread's thread_ts.
func ThreadRecord(file string) (Record, error) {
	value, err := readDocument(file, CollectionThread, threadFields)
	if err != nil {
		return Record{}, err
	}
	return newRecord(file, CollectionThread, fmt.Sprint(value["threadTs"]), value)
}

// FileRecord reads a benchmark Drive file. The benchmark has no file ids, so
// the record key is the id the manifest gives the file.
func FileRecord(file, id string) (Record, error) {
	value, err := readDocument(file, CollectionFile, fileFields)
	if err != nil {
		return Record{}, err
	}
	return newRecord(file, CollectionFile, id, value)
}

// IssueRecord reads a benchmark Jira issue file. The record key is the issue
// key.
func IssueRecord(file string) (Record, error) {
	value, err := readDocument(file, CollectionIssue, issueFields)
	if err != nil {
		return Record{}, err
	}
	return newRecord(file, CollectionIssue, fmt.Sprint(value["key"]), value)
}

func newRecord(file, collection, rkey string, value map[string]any) (Record, error) {
	if _, err := syntax.ParseRecordKey(rkey); err != nil {
		return Record{}, fmt.Errorf("%s: %q is not a valid record key", file, rkey)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return Record{}, fmt.Errorf("%s: %w", file, err)
	}
	if len(encoded) > maxRecordBytes {
		return Record{}, fmt.Errorf(
			"%s: the record is %d bytes, over the 1 MB limit", file, len(encoded),
		)
	}
	return Record{Collection: collection, RKey: rkey, Value: value}, nil
}

// readDocument reads a benchmark JSON document and keeps the listed fields
// under their record names. Absent optional fields are left out.
func readDocument(file, collection string, fields []field) (map[string]any, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	value := map[string]any{"$type": collection}
	for _, f := range fields {
		if f.kind == kindBody {
			body, err := documentBody(doc, f.source)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", file, err)
			}
			if body == "" {
				return nil, fmt.Errorf("%s: missing required field %q", file, f.source)
			}
			value[f.record] = body
			continue
		}
		raw, ok := doc[f.source]
		if !ok || string(raw) == "null" {
			if f.required {
				return nil, fmt.Errorf("%s: missing required field %q", file, f.source)
			}
			continue
		}
		switch f.kind {
		case kindString:
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return nil, fmt.Errorf("%s: field %q is not a string", file, f.source)
			}
			if s == "" && f.required {
				return nil, fmt.Errorf("%s: missing required field %q", file, f.source)
			}
			value[f.record] = s
		case kindStrings:
			var list []string
			if err := json.Unmarshal(raw, &list); err != nil {
				return nil, fmt.Errorf("%s: field %q is not a list of strings", file, f.source)
			}
			// []any, so a built value equals the same value read back
			// from JSON.
			items := make([]any, len(list))
			for i, s := range list {
				items[i] = s
			}
			value[f.record] = items
		}
	}
	return value, nil
}

// documentBody returns a document's text: the named field when it is there,
// otherwise the fields the document lists in content_field_names. Several
// fields are joined under their names; a list is one item per line.
func documentBody(doc map[string]json.RawMessage, name string) (string, error) {
	if raw, ok := doc[name]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", fmt.Errorf("field %q is not a string", name)
		}
		return s, nil
	}
	var names []string
	if raw, ok := doc["content_field_names"]; ok {
		if err := json.Unmarshal(raw, &names); err != nil {
			return "", errors.New(`field "content_field_names" is not a list of strings`)
		}
	}
	var parts []string
	for _, n := range names {
		raw, ok := doc[n]
		if !ok || string(raw) == "null" {
			continue
		}
		text, err := bodyText(raw)
		if err != nil {
			return "", fmt.Errorf("field %q: %w", n, err)
		}
		if text == "" {
			continue
		}
		if len(names) > 1 {
			text = n + ":\n" + text
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n"), nil
}

// bodyText flattens one body field to text: a string as it is, a list as one
// item per line, anything else as JSON.
func bodyText(raw json.RawMessage) (string, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return compactJSON(raw)
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		var line string
		if json.Unmarshal(item, &line) != nil {
			var err error
			if line, err = compactJSON(item); err != nil {
				return "", err
			}
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), nil
}

func compactJSON(raw json.RawMessage) (string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	out, err := json.Marshal(v)
	return string(out), err
}

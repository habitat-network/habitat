# Demo Data Seeder Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Go CLI that, after an org admin approves it in a browser, loads a hand-authored Slack / Google Drive / Jira dataset into permissioned spaces under the org's DID on a local pear.

**Architecture:** Pure core, thin shell. A manifest plus source documents is turned into a `Desired` state (spaces, members, relations, records) by pure functions. An applier reads what the org already has over XRPC and writes only the difference. OAuth and `main` are the only parts that touch a browser or the network directly.

**Tech Stack:** Go 1.27 in the `integration` module, generated lexicon types from `api/`, pear's public XRPC endpoints, atproto OAuth with a localhost client id, testify, `net/http/httptest`.

**Spec:** `docs/superpowers/specs/2026-12-09-demo-data-seeder-design.md` (read it first; this plan argues from it).

## Global Constraints

- No changes to pear (`cmd/pear`, `internal/`). The seeder uses only public XRPC endpoints with a group-session token.
- Never commit EnterpriseRAG-Bench document content. Tests use fixtures written for the test. Fetched content goes to a cache directory outside the repo.
- All lexicons are under `network.habitat.demo.*` in `lexicons/network/habitat/demo/`. They are not added to the embed in `lexicons/atgrp.go`.
- Space types and policies:
  - `network.habitat.demo.team`, `network.habitat.demo.gdrive.drive`, `network.habitat.demo.gdrive.sharedFile`, `network.habitat.demo.jira.project`: policy `{"$type":"network.habitat.relationspace.policy"}`.
  - `network.habitat.demo.slack.channel`: policy `{"$type":"com.atproto.memberspace.policy"}`.
- Keys are the source's canonical ids: channel id, `thread_ts`, drive id, file id, project key, issue key, group id. `info` records use rkey `self`.
- `x@acme.com` is `did:web:x.test`. Any other domain is an error. The seeder creates no users and writes no org membership.
- No Search registration.
- A second run against the same org makes zero write calls.
- Relation roles are exactly `reader`, `writer`, `manager`.
- Dataset commit pin: `d36685e273713975ee20299bbf1ab64165575b3c` (same as `integration/mcp-evals/ragbench/fetch-dataset.sh`).
- Follow the repo's `go-tdd` skill for Go work. Commit after every task.

## Review Focus

1. A source document missing a required field (no `thread_ts`, no `key`) or producing a record over 1 MB: the run stops before any write and names the file. (Task 3)
2. Two documents mapping to the same key in the same space, or an id that is not a valid atproto record key: validation error naming both. (Tasks 2, 4)
3. A space already exists under the key but with a different policy type than the seeder wants: error naming the space, no writes into it. (Task 5)
4. The admin denies consent, the `state` does not match, or nobody approves within the timeout: a clear error and non-zero exit, nothing written. (Task 6)
5. A channel with more than 100 members: member writes are chunked at 100 per call. (Task 5)

## File Structure

```
lexicons/network/habitat/demo/
  team.json                     space type
  team/info.json
  slack/channel.json            space type
  slack/channel/info.json
  slack/channel/thread.json
  gdrive/drive.json             space type
  gdrive/drive/info.json
  gdrive/sharedFile.json        space type
  gdrive/file.json
  jira/project.json             space type
  jira/project/info.json
  jira/issue.json
integration/demoseed/
  main.go          flags, wiring, summary output
  manifest.go      Manifest types, Load, Validate, DID mapping
  source.go        benchmark JSON document -> record value
  fetch.go         download the manifest's documents into the cache
  desired.go       Manifest + documents -> Desired state
  client.go        XRPC client (bearer token) for the endpoints used
  apply.go         read current state, write the difference
  oauth.go         loopback OAuth authorization as the org
  dataset/acme.yaml
  testdata/        tiny manifest + invented documents for tests
  README.md
  *_test.go        one per file above; e2e_test.go behind a build tag
integration/moon.yml   add the demoseed task
```

---

### Task 1: Lexicons

**Files:**
- Create: the twelve files under `lexicons/network/habitat/demo/` listed above
- Generated: `api/habitat/demo_*.go`, `typescript/api/src/generated/network/habitat/demo/**`

**Interfaces:**
- Produces: Go record types in `github.com/habitat-network/habitat/api/habitat` named by lexgen from the NSIDs (e.g. `NetworkHabitatDemoSlackChannelThread`). Later tasks use the JSON field names below, not the Go type names.

- [ ] **Step 1: Write the twelve lexicon files** under `lexicons/network/habitat/demo/` with exactly these contents (formatted like the existing lexicons). Space types follow `lexicons/network/habitat/docs.json`; records follow `lexicons/network/habitat/docs/info.json`. Dates are plain strings because the benchmark's are not RFC 3339. People are display strings, not DIDs.

`team.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.team",
  "defs": {
    "main": {
      "type": "space",
      "description": "A team (a directory group) in a demo organization. The space key is the group's id in the source directory. The space holds no content of its own beyond an info record: it exists so other spaces can grant a role to everyone on the team. Access is decided by the space's relations (network.habitat.relationspace): leads are managers, members are readers.",
      "key": "any",
      "title": "Team",
      "collections": [
        "network.habitat.demo.team.info"
      ]
    }
  }
}
```

`team/info.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.team.info",
  "defs": {
    "main": {
      "type": "record",
      "description": "Describes a team. Written once under the literal key 'self' in the team's space.",
      "key": "literal:self",
      "record": {
        "type": "object",
        "required": [
          "name"
        ],
        "properties": {
          "name": {
            "type": "string",
            "description": "The team's display name.",
            "maxLength": 256
          },
          "description": {
            "type": "string",
            "description": "What the team does.",
            "maxLength": 2048
          }
        }
      }
    }
  }
}
```

`slack/channel.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.slack.channel",
  "defs": {
    "main": {
      "type": "space",
      "description": "A Slack channel. The space key is the channel's Slack id (like C04RUNTIME1). The space's member list (com.atproto.memberspace) is the channel's member list, so only people in the channel can read its threads. A public channel lists every member of the workspace.",
      "key": "any",
      "title": "Slack channel",
      "collections": [
        "network.habitat.demo.slack.channel.info",
        "network.habitat.demo.slack.channel.thread"
      ]
    }
  }
}
```

`slack/channel/info.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.slack.channel.info",
  "defs": {
    "main": {
      "type": "record",
      "description": "Describes a Slack channel. Written once under the literal key 'self' in the channel's space.",
      "key": "literal:self",
      "record": {
        "type": "object",
        "required": [
          "name",
          "isPrivate"
        ],
        "properties": {
          "name": {
            "type": "string",
            "description": "The channel's name, without the leading '#'.",
            "maxLength": 256
          },
          "isPrivate": {
            "type": "boolean",
            "description": "True for a private channel. A public channel's member list is everyone in the workspace."
          },
          "description": {
            "type": "string",
            "description": "The channel's purpose.",
            "maxLength": 2048
          }
        }
      }
    }
  }
}
```

`slack/channel/thread.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.slack.channel.thread",
  "defs": {
    "main": {
      "type": "record",
      "description": "One Slack thread: a root message and its replies, flattened to text. The record key is the thread's thread_ts, which is unique within its channel.",
      "key": "any",
      "record": {
        "type": "object",
        "required": [
          "threadTs",
          "text"
        ],
        "properties": {
          "threadTs": {
            "type": "string",
            "description": "Slack's timestamp id of the thread's root message.",
            "maxLength": 64
          },
          "firstMessageTs": {
            "type": "string",
            "description": "Timestamp id of the first message in the thread.",
            "maxLength": 64
          },
          "lastMessageTs": {
            "type": "string",
            "description": "Timestamp id of the last message in the thread.",
            "maxLength": 64
          },
          "participants": {
            "type": "array",
            "description": "Display names of the people and bots who posted in the thread, as the source shows them. Not DIDs.",
            "items": {
              "type": "string"
            }
          },
          "text": {
            "type": "string",
            "description": "The thread's messages in order, each prefixed with its author's display name.",
            "maxLength": 1048576
          }
        }
      }
    }
  }
}
```

`gdrive/drive.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.gdrive.drive",
  "defs": {
    "main": {
      "type": "space",
      "description": "A Google Drive shared drive. The space key is the drive's Google id. Access is decided by the space's relations (network.habitat.relationspace): each team with access to the drive is granted a role through a space relation to its network.habitat.demo.team space. Files that are shared exactly as the drive is live here; a file with sharing of its own lives in a network.habitat.demo.gdrive.sharedFile space instead.",
      "key": "any",
      "title": "Google shared drive",
      "collections": [
        "network.habitat.demo.gdrive.drive.info",
        "network.habitat.demo.gdrive.file"
      ]
    }
  }
}
```

`gdrive/drive/info.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.gdrive.drive.info",
  "defs": {
    "main": {
      "type": "record",
      "description": "Describes a Google shared drive. Written once under the literal key 'self' in the drive's space.",
      "key": "literal:self",
      "record": {
        "type": "object",
        "required": [
          "name"
        ],
        "properties": {
          "name": {
            "type": "string",
            "description": "The drive's name.",
            "maxLength": 256
          },
          "description": {
            "type": "string",
            "description": "What the drive is for.",
            "maxLength": 2048
          }
        }
      }
    }
  }
}
```

`gdrive/sharedFile.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.gdrive.sharedFile",
  "defs": {
    "main": {
      "type": "space",
      "description": "A Google Drive file whose sharing differs from its drive's. The space key is the file's Google id, and the space holds that one network.habitat.demo.gdrive.file record under the same key. Access is decided by the space's relations (network.habitat.relationspace): it inherits each role from its drive's space, and adds the people and teams the file is shared with directly.",
      "key": "any",
      "title": "Shared Google Drive file",
      "collections": [
        "network.habitat.demo.gdrive.file"
      ]
    }
  }
}
```

`gdrive/file.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.gdrive.file",
  "defs": {
    "main": {
      "type": "record",
      "description": "A Google Drive file with its text content. The record key is the file's Google id. It lives in its drive's space, or in its own network.habitat.demo.gdrive.sharedFile space when it has sharing of its own.",
      "key": "any",
      "record": {
        "type": "object",
        "required": [
          "title",
          "content"
        ],
        "properties": {
          "title": {
            "type": "string",
            "description": "The file's title.",
            "maxLength": 1024
          },
          "owner": {
            "type": "string",
            "description": "Display name of the file's owner, as the source shows it. Not a DID.",
            "maxLength": 256
          },
          "docType": {
            "type": "string",
            "description": "The kind of file.",
            "knownValues": [
              "doc",
              "sheet",
              "slides",
              "pdf"
            ],
            "maxLength": 64
          },
          "path": {
            "type": "string",
            "description": "The file's folder path within the drive.",
            "maxLength": 2048
          },
          "createdAt": {
            "type": "string",
            "description": "When the file was created, as the source gives it (a date, not necessarily RFC 3339).",
            "maxLength": 64
          },
          "lastModified": {
            "type": "string",
            "description": "When the file was last modified, as the source gives it.",
            "maxLength": 64
          },
          "collaborators": {
            "type": "array",
            "description": "Display names of people who worked on the file. Informational only: access comes from the space, not from this list.",
            "items": {
              "type": "string"
            }
          },
          "status": {
            "type": "string",
            "description": "The file's status, like 'draft' or 'final'.",
            "maxLength": 64
          },
          "tags": {
            "type": "array",
            "description": "Free-form tags.",
            "items": {
              "type": "string"
            }
          },
          "linkedArtifacts": {
            "type": "array",
            "description": "References to related items in other systems, as free text.",
            "items": {
              "type": "string"
            }
          },
          "content": {
            "type": "string",
            "description": "The file's text content.",
            "maxLength": 1048576
          }
        }
      }
    }
  }
}
```

`jira/project.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.jira.project",
  "defs": {
    "main": {
      "type": "space",
      "description": "A Jira project. The space key is the project key (like INT). Access is decided by the space's relations (network.habitat.relationspace): each team with a role in the project is granted it through a space relation to its network.habitat.demo.team space.",
      "key": "any",
      "title": "Jira project",
      "collections": [
        "network.habitat.demo.jira.project.info",
        "network.habitat.demo.jira.issue"
      ]
    }
  }
}
```

`jira/project/info.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.jira.project.info",
  "defs": {
    "main": {
      "type": "record",
      "description": "Describes a Jira project. Written once under the literal key 'self' in the project's space.",
      "key": "literal:self",
      "record": {
        "type": "object",
        "required": [
          "name",
          "projectKey"
        ],
        "properties": {
          "name": {
            "type": "string",
            "description": "The project's name.",
            "maxLength": 256
          },
          "projectKey": {
            "type": "string",
            "description": "The project key that prefixes its issue keys, like INT.",
            "maxLength": 32
          },
          "description": {
            "type": "string",
            "description": "What the project tracks.",
            "maxLength": 2048
          }
        }
      }
    }
  }
}
```

`jira/issue.json`

```json
{
  "lexicon": 1,
  "id": "network.habitat.demo.jira.issue",
  "defs": {
    "main": {
      "type": "record",
      "description": "A Jira issue. The record key is the issue key (like INT-1000001).",
      "key": "any",
      "record": {
        "type": "object",
        "required": [
          "key",
          "summary"
        ],
        "properties": {
          "key": {
            "type": "string",
            "description": "The issue key.",
            "maxLength": 64
          },
          "issueType": {
            "type": "string",
            "description": "The issue's type.",
            "knownValues": [
              "Bug",
              "Task",
              "Story",
              "Incident",
              "Service Request"
            ],
            "maxLength": 64
          },
          "summary": {
            "type": "string",
            "description": "The issue's one-line summary.",
            "maxLength": 1024
          },
          "description": {
            "type": "string",
            "description": "The issue's full description.",
            "maxLength": 1048576
          },
          "status": {
            "type": "string",
            "description": "The issue's workflow status, like 'In Progress'.",
            "maxLength": 64
          },
          "priority": {
            "type": "string",
            "description": "The issue's priority, like 'P2'.",
            "maxLength": 64
          },
          "severity": {
            "type": "string",
            "description": "The issue's severity, like 'Sev2'.",
            "maxLength": 64
          },
          "createdAt": {
            "type": "string",
            "description": "When the issue was created, as the source gives it (a date, not necessarily RFC 3339).",
            "maxLength": 64
          },
          "updatedAt": {
            "type": "string",
            "description": "When the issue was last updated, as the source gives it.",
            "maxLength": 64
          },
          "reporter": {
            "type": "string",
            "description": "Display name of the person who reported the issue. Not a DID.",
            "maxLength": 256
          },
          "assignee": {
            "type": "string",
            "description": "Display name of the person the issue is assigned to. Not a DID.",
            "maxLength": 256
          },
          "components": {
            "type": "array",
            "description": "The project components the issue touches.",
            "items": {
              "type": "string"
            }
          },
          "labels": {
            "type": "array",
            "description": "The issue's labels.",
            "items": {
              "type": "string"
            }
          },
          "linkedIssues": {
            "type": "array",
            "description": "Keys of related issues.",
            "items": {
              "type": "string"
            }
          }
        }
      }
    }
  }
}
```

- [ ] **Step 2: Check them.** Every file parses as JSON, each `id` matches its path, and every NSID in a space type's `collections` has a record lexicon file. Expected: 5 space types, 7 record types.

- [ ] **Step 3: Generate.** Run `moon run api:generate` at the repo root and the TypeScript API generate task (`moon run api:generate` resolves both per `lexgen.json` and `typescript/api`; check `typescript/api/moon.yml` for the exact task id).
Expected: new `api/habitat/demo_*.go` files and TS files; `go build ./api/...` passes; `git status` shows only new generated files plus the lexicons.

- [ ] **Step 4: Commit** (`lexicons: add network.habitat.demo.* for Slack, Drive, Jira and teams`).

---

### Task 2: Manifest

**Files:**
- Create: `integration/demoseed/manifest.go`, `integration/demoseed/manifest_test.go`, `integration/demoseed/testdata/tiny.yaml`

**Interfaces:**
- Produces:

```go
type Role string // "reader" | "writer" | "manager"

type Manifest struct {
    Teams  []Team    `yaml:"teams"`
    Slack  []Channel `yaml:"slack"`
    GDrive []Drive   `yaml:"gdrive"`
    Jira   []Project `yaml:"jira"`
}
type Team struct {
    ID, Name       string
    Leads, Members []string // emails
}
type Channel struct {
    ID, Name string
    Private  bool
    Members  []string // emails; may be empty only when Private is false
    Threads  []string // dataset paths
}
type Grant struct{ Team string; Role Role }
type Share struct{ User, Team string; Role Role } // exactly one of User, Team
type Drive struct {
    ID, Name string
    Grants   []Grant
    Files    []File
}
type File struct {
    ID, Path string
    Shares   []Share
}
type Project struct {
    Key, Name string // Key is the Jira project key, e.g. "INT"
    Grants    []Grant
    Issues    []string // dataset paths
}

func Load(path string) (*Manifest, error)       // parse + Validate
func (m *Manifest) Validate() error             // all problems, joined
func DIDForEmail(email string) (string, error)  // "x@acme.com" -> "did:web:x.test"
func (m *Manifest) AllUsers() []string          // every email mentioned, sorted, deduplicated
```

YAML keys are the lower-case field names (`id`, `name`, `leads`, `members`, `private`, `threads`, `grants`, `files`, `path`, `shares`, `user`, `team`, `role`, `key`, `issues`). Use whichever YAML library the `integration` module already depends on; add `gopkg.in/yaml.v3` if none.

- [ ] **Step 1: Write `testdata/tiny.yaml`**: 2 teams (`runtime`: lead `ava@acme.com`, member `maria@acme.com`; `sales`: member `noah@acme.com`), 1 private channel `C01PRIV` (`ava`, `maria`), 1 public channel `C02PUB` (no members listed), 1 drive `0ADRIVE1` granted `runtime` writer and `sales` reader with file `F1` (no shares) and file `F2` shared to user `sam@acme.com` as reader, 1 project `INT` granted `runtime` writer. Paths point at `testdata/sources/...` files created in Task 3.

- [ ] **Step 2: Write failing tests** in `manifest_test.go`:

```go
func TestDIDForEmail(t *testing.T) {
    did, err := DIDForEmail("ava@acme.com")
    require.NoError(t, err)
    require.Equal(t, "did:web:ava.test", did)
    _, err = DIDForEmail("ava@example.com")
    require.ErrorContains(t, err, "acme.com")
    _, err = DIDForEmail("not-an-email")
    require.Error(t, err)
}

func TestLoadTiny(t *testing.T) {
    m, err := Load("testdata/tiny.yaml")
    require.NoError(t, err)
    require.Equal(t, []string{"ava@acme.com", "maria@acme.com", "noah@acme.com", "sam@acme.com"}, m.AllUsers())
}
```

Plus a table test `TestValidateRejects`, each case a mutation of the tiny manifest and a substring the error must contain:

| mutation | error contains |
|---|---|
| grant names team `nope` | `unknown team "nope"` |
| role `admin` | `unknown role "admin"` |
| two channels with id `C01PRIV` | `duplicate channel id "C01PRIV"` |
| two files with id `F1` (even in different drives) | `duplicate file id "F1"` |
| private channel with no members | `private channel "C01PRIV" has no members` |
| share with both `user` and `team` | `exactly one of user or team` |
| channel id `C 01` | `not a valid record key` |
| member email `x@other.com` | `acme.com` |

- [ ] **Step 3: Run** `cd integration && go test ./demoseed -run 'TestDIDForEmail|TestLoadTiny|TestValidateRejects'`. Expected: FAIL (undefined).

- [ ] **Step 4: Implement `manifest.go`.** `Validate` collects every problem with `errors.Join` rather than stopping at the first. Record-key validity: use the syntax package pear uses if it is importable from the `integration` module, otherwise the atproto rule (1–512 chars of `A-Za-z0-9.-_:~`, not `.` or `..`).

- [ ] **Step 5: Run the tests.** Expected: PASS.

- [ ] **Step 6: Commit** (`demoseed: manifest types and validation`).

---

### Task 3: Source documents and fetching

**Files:**
- Create: `integration/demoseed/source.go`, `source_test.go`, `fetch.go`, `fetch_test.go`
- Create: `integration/demoseed/testdata/sources/slack/priv/1700000001-a.json`, `…/slack/pub/1700000002-b.json`, `…/google_drive/shared_drives/eng/f1.json`, `…/f2.json`, `…/jira/internal-support/INT-1-x.json` (invented content, same field names as the benchmark)

**Interfaces:**
- Produces:

```go
type Record struct {
    Collection string
    RKey       string
    Value      map[string]any // includes "$type"
}

// ThreadRecord reads a benchmark Slack thread file. rkey = thread_ts.
func ThreadRecord(file string) (Record, error)
// FileRecord reads a benchmark Drive file. rkey = id (from the manifest).
func FileRecord(file, id string) (Record, error)
// IssueRecord reads a benchmark Jira issue file. rkey = key.
func IssueRecord(file string) (Record, error)

// Fetch makes sure every path exists under cacheDir, downloading missing
// ones from baseURL + "/" + path. Returns the local directory to read from.
func Fetch(ctx context.Context, hc *http.Client, baseURL, cacheDir string, paths []string) error

const DatasetBaseURL = "https://raw.githubusercontent.com/onyx-dot-app/EnterpriseRAG-Bench/d36685e273713975ee20299bbf1ab64165575b3c/generated_data/sources"
```

Benchmark field → record field (snake_case in the source, camelCase in the record):

- Slack: `thread_ts`→`threadTs`, `first_message_ts`, `last_message_ts`, `participants`, `text`. (`channel` is dropped; the space carries it.)
- Drive: `title`, `owner`, `doc_type`, `path`, `created_at`, `last_modified`, `collaborators`, `status`, `tags`, `linked_artifacts`, `content`.
- Jira: `key`, `issue_type`, `summary`, `status`, `priority`, `severity`, `created_at`, `updated_at`, `reporter`, `assignee`, `components`, `labels`, `linked_issues`, `description`.

Everything else in the source is dropped. Absent optional fields are omitted from `Value`, not written as empty.

- [ ] **Step 1: Write the fixture documents** (a few lines of invented text each).

- [ ] **Step 2: Write failing tests** in `source_test.go`:

```go
func TestThreadRecord(t *testing.T) {
    r, err := ThreadRecord("testdata/sources/slack/priv/1700000001-a.json")
    require.NoError(t, err)
    require.Equal(t, "network.habitat.demo.slack.channel.thread", r.Collection)
    require.Equal(t, "1700000001", r.RKey)
    require.Equal(t, "network.habitat.demo.slack.channel.thread", r.Value["$type"])
    require.Equal(t, "1700000001", r.Value["threadTs"])
    require.NotContains(t, r.Value, "channel")
}
func TestFileRecordUsesManifestID(t *testing.T) {
    r, err := FileRecord("testdata/sources/google_drive/shared_drives/eng/f1.json", "F1")
    require.NoError(t, err)
    require.Equal(t, "network.habitat.demo.gdrive.file", r.Collection)
    require.Equal(t, "F1", r.RKey)
    require.Contains(t, r.Value, "lastModified")
}
func TestIssueRecord(t *testing.T) { /* rkey == "INT-1", Collection == "network.habitat.demo.jira.issue", has "issueType" */ }
```

Review Focus 1:

```go
func TestMissingRequiredField(t *testing.T) {
    // a temp file: Slack thread JSON without thread_ts
    _, err := ThreadRecord(path)
    require.ErrorContains(t, err, "thread_ts")
    require.ErrorContains(t, err, filepath.Base(path))
}
func TestRecordTooLarge(t *testing.T) {
    // a temp Drive file whose content is 1<<20 + 1 bytes
    _, err := FileRecord(path, "BIG")
    require.ErrorContains(t, err, "1 MB")
}
```

And in `fetch_test.go`, against an `httptest.Server` that counts requests:

```go
func TestFetchDownloadsOnlyMissing(t *testing.T) {
    // two paths, one already present in cacheDir -> exactly 1 request,
    // both files present afterwards, nested directories created
}
func TestFetchReportsHTTPError(t *testing.T) {
    // server returns 404 -> error contains the path
}
```

- [ ] **Step 3: Run** `go test ./demoseed -run 'Record|Fetch|Missing'`. Expected: FAIL.

- [ ] **Step 4: Implement `source.go` and `fetch.go`.** Size check is on the JSON-encoded `Value`. `Fetch` writes to a temp file and renames, so an interrupted download is never mistaken for a cached one.

- [ ] **Step 5: Run the tests.** Expected: PASS.

- [ ] **Step 6: Commit** (`demoseed: map benchmark documents to records, fetch on demand`).

---

### Task 4: Desired state

**Files:**
- Create: `integration/demoseed/desired.go`, `desired_test.go`

**Interfaces:**
- Consumes: `Manifest`, `Role`, `DIDForEmail`, `Record`, `ThreadRecord`, `FileRecord`, `IssueRecord`.
- Produces:

```go
const (
    TypeTeam       = "network.habitat.demo.team"
    TypeChannel    = "network.habitat.demo.slack.channel"
    TypeDrive      = "network.habitat.demo.gdrive.drive"
    TypeSharedFile = "network.habitat.demo.gdrive.sharedFile"
    TypeProject    = "network.habitat.demo.jira.project"
)

type SpaceRef struct{ Type, SKey string }
func (r SpaceRef) URI(orgDID string) string // "at://<orgDID>/space/<Type>/<SKey>"

type UserRelation struct{ DID string; Role Role }
type SpaceRelation struct {
    Subject     SpaceRef
    SubjectRole Role
    Role        Role
}
type Space struct {
    Ref            SpaceRef
    MemberSpace    bool     // true: memberspace policy; false: relationspace
    Members        []string // DIDs; MemberSpace only
    UserRelations  []UserRelation
    SpaceRelations []SpaceRelation
    Records        []Record
}
type Desired struct{ Spaces []Space } // teams first, then channels, drives, shared files, projects

// Build reads the manifest's documents from sourcesDir.
func Build(m *Manifest, sourcesDir string) (*Desired, error)
```

Rules (from the spec's Space model):

- Team: `UserRelations` = `manager` for each lead, `reader` for each member (a lead who is also listed as a member is `manager`). One `info` record.
- Channel: `MemberSpace`; `Members` = the listed members, or `m.AllUsers()` when the channel is not private and lists none. `info` + one thread record per path.
- Drive / project: one `SpaceRelation{Subject: team space, SubjectRole: "reader", Role: grant.Role}` per grant. `info` + records. A file with `Shares` is *not* in the drive's records.
- Shared file: `SpaceRef{TypeSharedFile, file.ID}`; three `SpaceRelation`s to its drive (`reader→reader`, `writer→writer`, `manager→manager`); each share adds a `UserRelation` (user) or a `SpaceRelation` with `SubjectRole: "reader"` (team); its one file record.
- A project's `Key` must equal the prefix (before the first `-`) of every issue key in it.

- [ ] **Step 1: Write failing tests** in `desired_test.go`, all building from `testdata/tiny.yaml` and `testdata/sources`:

```go
func TestBuildTeams(t *testing.T) {
    // space {TypeTeam,"runtime"}: UserRelations == [{did:web:ava.test manager} {did:web:maria.test reader}],
    // one record, collection "network.habitat.demo.team.info", rkey "self"
}
func TestBuildPrivateChannel(t *testing.T) {
    // {TypeChannel,"C01PRIV"}: MemberSpace, Members == [did:web:ava.test did:web:maria.test],
    // records: info(self, isPrivate true) + thread rkey "1700000001"
}
func TestBuildPublicChannelListsEveryone(t *testing.T) {
    // {TypeChannel,"C02PUB"}: Members == the four DIDs of AllUsers()
}
func TestBuildDriveInheritsFromTeams(t *testing.T) {
    // {TypeDrive,"0ADRIVE1"}: SpaceRelations ==
    //   [{team runtime, reader, writer} {team sales, reader, reader}]
    // file records: only rkey "F1"
}
func TestBuildSharedFile(t *testing.T) {
    // {TypeSharedFile,"F2"}: three SpaceRelations to {TypeDrive,"0ADRIVE1"} with equal roles,
    // UserRelations == [{did:web:sam.test reader}], records == file rkey "F2"
}
func TestBuildProject(t *testing.T) {
    // {TypeProject,"INT"}: SpaceRelations == [{team runtime, reader, writer}], issue rkey "INT-1"
}
func TestBuildIsDeterministic(t *testing.T) {
    // two Builds are reflect.DeepEqual; Spaces order is teams, channels, drives, shared files, projects
}
func TestSpaceRefURI(t *testing.T) {
    require.Equal(t, "at://did:web:acme.test/space/network.habitat.demo.team/runtime",
        SpaceRef{TypeTeam, "runtime"}.URI("did:web:acme.test"))
}
```

Review Focus 2:

```go
func TestBuildRejectsDuplicateRKey(t *testing.T) {
    // a channel listing two files with the same thread_ts
    // -> error contains "duplicate" and both file names
}
func TestBuildRejectsProjectKeyMismatch(t *testing.T) {
    // project key "CS" listing INT-1 -> error contains `"INT-1"` and `"CS"`
}
```

- [ ] **Step 2: Run** `go test ./demoseed -run 'Build|SpaceRefURI'`. Expected: FAIL.
- [ ] **Step 3: Implement `desired.go`.** Sort members and relations so output is deterministic.
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit** (`demoseed: build desired spaces, relations and records from the manifest`).

---

### Task 5: XRPC client and applier

**Files:**
- Create: `integration/demoseed/client.go`, `apply.go`, `apply_test.go`

**Interfaces:**
- Consumes: `Desired`, `Space`, `SpaceRef`, `Record`.
- Produces:

```go
type Client struct {
    Base  string       // pear origin, e.g. "https://pear.local.habitat.network"
    Token string       // group-session access token (Bearer)
    HTTP  *http.Client
}
// One method per endpoint, using the generated input/output types from
// api/comatproto and api/habitat where the integration module can import them:
//   com.atproto.space.createSpace, getSpace, listRecords, applyWrites
//   com.atproto.memberspace.listMembers, putMembers
//   network.habitat.relationship.listRelations, setUserRelation, setSpaceRelation
// XRPC errors are returned as *XRPCError{Status int; Name, Message string}.

type Summary struct {
    SpacesCreated, SpacesExisting   int
    MembersAdded, RelationsSet      int
    RecordsCreated, RecordsUpdated  int
    RecordsUnchanged                int
}
func (s Summary) Writes() int // every counter except SpacesExisting and RecordsUnchanged

func Apply(ctx context.Context, c *Client, orgDID string, d *Desired, log io.Writer) (Summary, error)
```

`Apply`, per space in `d.Spaces` order:

1. `getSpace`. Not found → `createSpace` with the fixed skey and policy. Found → compare its policy `$type` to the wanted one; a mismatch is an error (Review Focus 3).
2. Member space: `listMembers` (follow cursors), `putMembers` only for DIDs not already present with `read` and `write` true, in chunks of 100. New members get `read: true, write: true`.
3. Relation space: `listRelations`, then `setUserRelation` / `setSpaceRelation` only for relations that are absent or hold a different role.
4. Records: `listRecords` per collection (follow cursors), compare each desired value to the stored one after a JSON round-trip, then one `applyWrites` per space with `create` for absent rkeys and `update` for changed ones. No call when nothing differs. Send `validate: false`.

Nothing is ever deleted.

- [ ] **Step 1: Write a fake pear** in `apply_test.go`: an `httptest.Server` holding spaces, members, relations and records in maps, implementing the nine endpoints above, rejecting requests without `Authorization: Bearer test-token` with 401, rejecting `putMembers` with more than 100 members with 400, and counting write calls by NSID. Before writing it, read the real handlers' request/response shapes in `internal/pearserver/` (`space_create_space.go`, `space_apply_writes.go`, `memberspace_members.go`, and the relationship handlers) so the fake matches pear, including the error name for a missing space.

- [ ] **Step 2: Write failing tests:**

```go
func TestApplyCreatesEverything(t *testing.T) {
    // Build(tiny) -> Apply -> fake holds 7 spaces (2 teams, 2 channels, 1 drive, 1 shared file, 1 project);
    // channel C01PRIV members == ava, maria; drive has 2 space relations;
    // shared file F2 has 3 space relations + 1 user relation;
    // Summary.SpacesCreated == 7
}
func TestApplyTwiceWritesNothing(t *testing.T) {
    // second Apply: fake's write-call count unchanged, Summary.Writes() == 0,
    // Summary.SpacesExisting == 7
}
func TestApplyUpdatesChangedRecordOnly(t *testing.T) {
    // change one thread's text in the fake -> next Apply sends one applyWrites
    // with exactly one update; RecordsUpdated == 1
}
func TestApplyChangesRole(t *testing.T) {
    // fake has sam as writer on F2 -> Apply sets reader; RelationsSet == 1
}
func TestApplyRejectsPolicyMismatch(t *testing.T) {            // Review Focus 3
    // fake already has {TypeChannel,"C01PRIV"} with the relationspace policy
    // -> error contains "C01PRIV" and "policy"; no writes into that space
}
func TestApplyChunksMembers(t *testing.T) {                    // Review Focus 5
    // a Desired with one member space of 250 DIDs -> three putMembers calls (100, 100, 50)
}
func TestApplyStopsOnUnauthorized(t *testing.T) {
    // Client.Token = "wrong" -> error is *XRPCError with Status 401
}
```

- [ ] **Step 3: Run** `go test ./demoseed -run Apply`. Expected: FAIL.
- [ ] **Step 4: Implement `client.go` and `apply.go`.** Log one line per space to `log` (created / present, counts).
- [ ] **Step 5: Run the tests.** Expected: PASS.
- [ ] **Step 6: Commit** (`demoseed: apply desired state over XRPC, writing only differences`).

---

### Task 6: Authorizing as the org

**Files:**
- Create: `integration/demoseed/oauth.go`, `oauth_test.go`

**Interfaces:**
- Produces:

```go
type AuthConfig struct {
    Pear    string             // pear origin
    OrgDID  string
    Scope   string
    Open    func(url string)   // shows the URL to the person; main prints it and tries the OS opener
    Timeout time.Duration      // main passes 5 minutes
    HTTP    *http.Client
}
// Authorize runs the atproto OAuth code flow with PKCE as a localhost client
// and returns the access token of a group session for OrgDID.
func Authorize(ctx context.Context, cfg AuthConfig) (token string, err error)

// Scope is what the seeder asks for.
func Scope(orgDID string) string
```

Flow (see `internal/clientmetadata/localhost.go`, `internal/oauthserver/loopback.go`, and `e2e/harness/oauth.ts` for a working PKCE client):

1. Listen on `127.0.0.1:0`. `redirect_uri` = `http://127.0.0.1:<port>/callback`.
2. `client_id` = `http://localhost?redirect_uri=<escaped redirect_uri>&scope=<escaped scope>`.
3. Read `<Pear>/.well-known/oauth-authorization-server` for the PAR, authorize and token endpoints.
4. PAR with `client_id`, `redirect_uri`, `scope`, `state`, `code_challenge` (S256), `login_hint=<OrgDID>`, `response_type=code`.
5. `cfg.Open(authorizeEndpoint + "?client_id=…&request_uri=…")`.
6. On `/callback`: check `state`, surface an `error` parameter, exchange `code` + verifier at the token endpoint, answer the browser with a short "you can close this tab" page.

`Scope(orgDID)` starts from this and is adjusted to what `internal/scope/scope.go` actually accepts (verify by parsing it with that package in a test if it is importable, otherwise against a running pear in Task 8):

```
atproto
space:<T>?authority=<orgDID>&collection=*&action=read&action=create&action=update&action=delete&manage=create&manage=update      (one per space type T, five in all)
rpc:network.habitat.relationship.setUserRelation?aud=*
rpc:network.habitat.relationship.setSpaceRelation?aud=*
rpc:network.habitat.relationship.listRelations?aud=*
```

- [ ] **Step 1: Write failing tests** against a fake authorization server (`httptest.Server` serving the metadata document, PAR, and token endpoints; the test's `Open` plays the browser by GETting the URL, and the fake's authorize handler redirects to `redirect_uri`):

```go
func TestAuthorizeHappyPath(t *testing.T) {
    // fake asserts: PAR carried login_hint == orgDID, code_challenge_method == S256,
    // client_id starts with "http://localhost?"; token request carried the matching code_verifier.
    // Authorize returns "tok-123".
}
func TestAuthorizeDenied(t *testing.T) {                 // Review Focus 4
    // fake redirects with error=access_denied -> error contains "access_denied"
}
func TestAuthorizeStateMismatch(t *testing.T) {          // Review Focus 4
    // fake redirects with a different state -> error contains "state"
}
func TestAuthorizeTimesOut(t *testing.T) {               // Review Focus 4
    // Open does nothing, Timeout 50ms -> error contains "timed out"; listener is closed
}
func TestScopeNamesEverySpaceType(t *testing.T) {
    // Scope("did:web:acme.test") contains each of the five type NSIDs and "atproto"
}
```

- [ ] **Step 2: Run** `go test ./demoseed -run 'Authorize|Scope'`. Expected: FAIL.
- [ ] **Step 3: Implement `oauth.go`.** The token is returned and never written to disk.
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit** (`demoseed: authorize as the org through a loopback OAuth client`).

---

### Task 7: CLI, dataset and docs

**Files:**
- Create: `integration/demoseed/main.go`, `main_test.go`, `dataset/acme.yaml`, `README.md`
- Modify: `integration/moon.yml` (add task), `integration/mcp-evals/README.md` only if it lists sibling tools

**Interfaces:**
- Consumes: `Load`, `Fetch`, `DatasetBaseURL`, `Build`, `Authorize`, `Scope`, `Client`, `Apply`, `Summary`.
- Produces: `go run ./demoseed -pear <url> -org <handle-or-did> [-manifest dataset/acme.yaml] [-cache ~/.cache/habitat/demoseed] [-dry-run]`

`main` order: load manifest → fetch documents → `Build` (so every validation error appears before the browser opens) → resolve `-org` to a DID (a `did:` value is used as is; a handle is resolved with `com.atproto.identity.resolveHandle` on pear) → `Authorize` → `Apply` → print the summary. `-dry-run` stops after `Build` and prints the planned spaces with member, relation and record counts. Any error exits non-zero.

- [ ] **Step 1: Write failing test** `TestDryRunPrintsPlan`: run the command's `run(args []string, stdout io.Writer) error` with `-dry-run -manifest testdata/tiny.yaml -cache testdata` and no `-pear`; output contains `network.habitat.demo.slack.channel/C01PRIV` and `7 spaces`; no network access happens (pass an `http.Client` whose transport fails the test if used).

- [ ] **Step 2: Run it.** Expected: FAIL. **Step 3: Implement `main.go`** with a testable `run`. **Step 4: Run it.** Expected: PASS.

- [ ] **Step 5: Author `dataset/acme.yaml`.** List candidate paths with a blobless fetch outside the repo (`git fetch --depth 1 --filter=blob:none origin d36685e…` then `git ls-tree -r --name-only FETCH_HEAD generated_data/sources/<dir>`), and take the first N by name from each directory:

| Kind | id | name | who | documents |
|---|---|---|---|---|
| team | `runtime` | Serving Runtime | lead ava; maria, ryan | |
| team | `product` | Product | lead priya; alex | |
| team | `sales` | Sales | lead dylan; chloe, liam | |
| team | `finance` | Finance | lead zoe; omar | |
| team | `support` | Support | lead noah; liam | |
| channel | `C01GENERAL0` | general | public | 20 from `slack/general` |
| channel | `C02ANNOUNCE` | announcements | public | 10 from `slack/announcements` |
| channel | `C03ENGRUNTM` | eng-runtime | private: runtime team + priya | 20 from `slack/eng-runtime` |
| channel | `C04ENGONCAL` | eng-oncall | private: ava, maria, noah | 20 from `slack/eng-oncall` |
| channel | `C05SALES000` | sales | private: sales team | 15 from `slack/sales` |
| channel | `C06FINANCE0` | finance | private: finance team + ava | 15 from `slack/finance` |
| drive | `0ACompanyDrv01PVA` | company | all five teams reader | 25 from `shared_drives/company` |
| drive | `0AEngDrive0002PVA` | engineering | runtime writer, product reader | 35 from `shared_drives/engineering/serving-runtime` |
| drive | `0AFinLegal0003PVA` | finance-and-legal | finance manager | 20 from `shared_drives/finance-and-legal` |
| drive | `0AGoToMkt00004PVA` | go-to-market | sales writer, product reader | 20 from `shared_drives/go-to-market` |
| project | `INT` | Internal Support | support writer, runtime reader | 50 from `jira/internal-support` |
| project | (prefix of the issue keys in `jira/customer-support`) | Customer Support | support writer, sales reader | 50 from `jira/customer-support` |

All emails are `<first name>@acme.com`. `sam@acme.com` is in no team and no private channel, and gets one file in `engineering` shared to them as `reader`. One file in `finance-and-legal` is shared to team `sales` as `reader`, and one in `go-to-market` to `ava@acme.com` as `writer`. Drive file ids are 28-character strings in Google's style, unique, derived from the file name so they are stable (e.g. `1` + the first 27 hex chars of the name's SHA-256). If a directory has fewer documents than asked, take what exists.

- [ ] **Step 6: Check the real dataset.** Run `go run ./demoseed -dry-run` (default manifest, real fetch). Expected: exit 0; 5 teams, 6 channels, 4 drives, 3 shared files, 2 projects; about 100 threads, 100 files, 100 issues. Fix any path or key-prefix problems it reports. Confirm nothing under the cache directory is inside the repo.

- [ ] **Step 7: Write `README.md`**: what the tool is for, the local run-through from the spec's "Running it" (create the org as `<admin>.test`, run, approve, then add the other `.test` users by hand; order does not matter), the flags, the manifest format, how keys are chosen, that Search will not show the records, and that the benchmark content is fetched and never committed. Add to `integration/moon.yml`:

```yaml
  # Loads the demo Slack / Drive / Jira dataset into an org; see demoseed/README.md.
  #   moon run integration:demoseed -- -pear https://pear.local.habitat.network -org acme.test
  demoseed:
    command: go run ./demoseed
    options:
      cache: false
      runInCI: false
```

- [ ] **Step 8: Run** `cd integration && go vet ./demoseed && go test ./demoseed`. Expected: PASS.
- [ ] **Step 9: Commit** (`demoseed: CLI, acme dataset manifest and README`).

---

### Task 8: End-to-end check against a local pear

**Files:**
- Create: `integration/demoseed/e2e_test.go` (build tag `e2e`)
- Modify: `integration/demoseed/README.md` (how to run it)

**Interfaces:**
- Consumes: everything above, plus `network.habitat.relationship.checkUserRelation` and `com.atproto.memberspace.listMembers` through `Client`.

This test is run by hand against a running local pear, with a person approving in the browser, as the spec allows. It reads `DEMOSEED_PEAR` and `DEMOSEED_ORG` and skips when they are unset.

- [ ] **Step 1: Write `TestE2ESeedTiny`** (`//go:build e2e`): `Authorize` (printing the URL via `t.Log` and stdout), `Build` from `testdata/tiny.yaml`, `Apply`, then assert through the group session:

| check | expected |
|---|---|
| `listMembers` on channel `C01PRIV` | exactly `did:web:ava.test`, `did:web:maria.test` |
| `checkUserRelation` maria, `writer`, drive `0ADRIVE1` | allowed (inherited from team `runtime`) |
| `checkUserRelation` noah, `reader`, drive `0ADRIVE1` | allowed (team `sales`) |
| `checkUserRelation` noah, `writer`, drive `0ADRIVE1` | denied |
| `checkUserRelation` sam, `reader`, drive `0ADRIVE1` | denied |
| `checkUserRelation` sam, `reader`, shared file `F2` | allowed (direct share) |
| `checkUserRelation` maria, `writer`, shared file `F2` | allowed (inherited from the drive) |
| `checkUserRelation` noah, `reader`, project `INT` | denied |
| second `Apply` | `Summary.Writes() == 0` |

- [ ] **Step 2: Run it** against a local pear with a freshly created org: `DEMOSEED_PEAR=… DEMOSEED_ORG=… go test -tags e2e ./demoseed -run TestE2ESeedTiny -v`. Expected: PASS. If the scope string is refused or a call is forbidden, fix `Scope` (Task 6) and note the working value in the README. If this cannot be run in the executing environment (no local pear or no browser), say so plainly in the handoff rather than marking it done.

- [ ] **Step 3: Run the full dataset once** with `moon run integration:demoseed -- -pear … -org …`, then again. Expected: the second run's summary shows 0 writes.

- [ ] **Step 4: Commit** (`demoseed: end-to-end check against a local pear`).

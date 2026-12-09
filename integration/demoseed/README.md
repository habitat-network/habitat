# demoseed

Loads a small demo organization into a local pear: who is on which team, who
is in which Slack channel, which teams can open which Google shared drive or
Jira project, and about 100 documents from each source. It exists to show
permission-aware syncing before real connectors do: after a run, two members
of the org see different data, and the reason is visible in the spaces and
relations under the org's DID.

It uses only pear's public XRPC API with a token an org admin approves in a
browser, the same path a third-party connector would take.

## Running it

The org must already exist, and you must be able to sign in as one of its
admins. On a fresh local environment:

1. Sign in to the app as `<admin>.test` and create the org (say `acme.test`).
2. Run the seeder:

   ```bash
   moon run integration:demoseed -- -pear https://pear.local.habitat.network -org acme.test
   ```

   It prints a URL (and tries to open it). Approve as the admin. The token
   stays in memory and is gone when the command exits.
3. Sign in as the other `.test` users and add them to the org.

Steps 2 and 3 can happen in either order. The seeder never creates users or
org memberships; it stores permissions against DIDs, and they apply whenever
the person shows up.

Run it again whenever you like. A second run against the same org reads what
is there and writes nothing (`Total writes: 0`). A failed run can simply be
run again. Nothing is ever removed: members, relations and records a later
manifest no longer names stay.

## Flags

| Flag | Meaning |
|---|---|
| `-pear <url>` | pear's origin. Required unless `-dry-run`. |
| `-org <handle or DID>` | the org to seed. A handle is resolved on pear. Required unless `-dry-run`. |
| `-manifest <file>` | the dataset manifest. Default: the built-in `dataset/acme.yaml`. |
| `-cache <dir>` | where downloaded documents are kept. Default: `~/.cache/habitat/demoseed`. |
| `-dry-run` | fetch and check the dataset, print the planned spaces, and stop. |

Every problem with the manifest or its documents is reported before the
browser opens.

## What it creates

All spaces belong to the org. Lexicons are in
`lexicons/network/habitat/demo/`.

| Space type | Key | Who gets access |
|---|---|---|
| `network.habitat.demo.team` | group id (`runtime`) | a user relation per person: leads `manager`, members `reader` |
| `network.habitat.demo.slack.channel` | channel id (`C03ENGRUNTM`) | a member list: the channel's members. A public channel lists everyone in the manifest. |
| `network.habitat.demo.gdrive.drive` | drive id | a space relation per granted team |
| `network.habitat.demo.gdrive.sharedFile` | file id | inherits each role from its drive, plus the file's own shares |
| `network.habitat.demo.jira.project` | project key (`INT`) | a space relation per granted team |

Records: an `info` record (key `self`) in each team, channel, drive and
project; one `slack.channel.thread` per thread (key: its `thread_ts`); one
`gdrive.file` per file (key: its file id), in the drive's space or, when the
file has shares of its own, in its own `sharedFile` space; one `jira.issue`
per issue (key: the issue key).

Keys are what the real source calls the thing, so a later connector syncing
the same source lands on the same spaces and records.

## The manifest

```yaml
teams:
  - id: runtime
    name: Serving Runtime
    leads: [ava@acme.com]
    members: [maria@acme.com]
slack:
  - id: C03ENGRUNTM
    name: eng-runtime
    private: true                 # a public channel may leave members out
    members: [ava@acme.com]
    threads: [slack/eng-runtime/….json]
gdrive:
  - id: 0AEngDrive0002PVA
    name: engineering
    grants: [{ team: runtime, role: writer }]
    files:
      - id: 1371dc27f6bcaeb9bb6b393ba73b
        path: google_drive/shared_drives/engineering/….json
        shares: [{ user: sam@acme.com, role: reader }]   # or { team: …, role: … }
jira:
  - key: INT
    name: Internal Support
    grants: [{ team: support, role: writer }]
    issues: [jira/internal-support/INT-….json]
```

- `x@acme.com` is the local test identity `x.test` (`did:web:x.test`). Any
  other domain is an error. There is no users list.
- Roles are `reader`, `writer` and `manager`.
- A grant gives everyone on the team (leads included) the role.
- Ids must be valid atproto record keys and unique within their kind; file
  ids are unique across all drives.
- An issue's key must start with its project's key.

## The documents

Document paths are relative to `generated_data/sources` in
[EnterpriseRAG-Bench](https://github.com/onyx-dot-app/EnterpriseRAG-Bench),
at the commit pinned in `fetch.go` (the same one
`mcp-evals/ragbench/fetch-dataset.sh` uses). Only the documents the manifest
names are downloaded, into `<cache>/sources`, the first time they are needed.

The dataset asks to be kept out of training corpora. Its content is never
committed here: keep the cache outside the repository. The tests use
documents written for them, in `testdata/sources`.

Document text keeps the benchmark's own people and company names; only
permissions use the manifest's users. Fields the lexicons do not have are
dropped. A document's body is its `text` (Slack) or `content` (Drive) field,
or, when the benchmark names other fields in `content_field_names`, those
fields joined.

## Limits

- Search will not show these records: the collections are not registered for
  the org.
- Local pear only.
- The seeder asks for `atproto` and
  `space:*?authority=<org DID>&collection=*&action=read&action=create&action=update&manage=create&manage=update`:
  reading and writing records in any of the org's spaces, and creating and
  managing them, but no deleting. It names every space type, not just the
  five above, because pear only issues an org token to a client whose id is
  at most 384 bytes, and a localhost client's id carries its whole scope: one
  scope per type does not fit. The session is still limited to what the
  approving member's roles allow.
- Pear's consent page has no "deny" that redirects back. To decline, close
  the tab and press Ctrl-C in the terminal; otherwise the seeder gives up
  after 5 minutes. Nothing is written either way.

## Tests

```bash
go test ./demoseed
```

These use a fake pear and documents written for the tests.

There is also an end-to-end check against a running local pear, run by hand
(it is not part of `moon ci`). It seeds `testdata/tiny.yaml` into a real org,
asks you to approve in the browser as an admin of that org, then checks
through pear that team-inherited and per-file access work, that people
without a grant are denied, and that a second run writes nothing:

```bash
DEMOSEED_PEAR=https://pear.local.habitat.network DEMOSEED_ORG=acme.test go test -tags e2e ./demoseed -run TestE2ESeedTiny -v
```

Use a freshly created org: the test's spaces (`C01PRIV`, `0ADRIVE1`, …) are
never removed.

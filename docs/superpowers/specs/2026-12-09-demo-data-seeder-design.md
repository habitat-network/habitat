# Demo data seeder: Slack, Google Drive and Jira as permissioned spaces

## Intent

We want a demo environment that shows how Habitat organizes an
organization's data and keeps each source's permission boundaries when it
syncs. Real connectors come later. Until then, a script loads a small,
hand-authored dataset into an org: who is on which team, who is in which
Slack channel, which teams can open which drive or Jira project, and about
100 documents per source.

The point of the demo is **permission-aware syncing**: after a run, two
different members of the org see different data, and the reason is visible
in the spaces and relations under the org's DID.

## Goals

- Lexicons for Slack, Google Drive, Jira and teams (space types and record
  types).
- A committed dataset manifest that lists users, teams and permissions
  explicitly, and names which sample documents go where.
- A Go CLI that has an org admin authorize the org in a browser, then
  creates spaces, permissions and records through pear's public XRPC API.
- Safe to re-run: a second run against the same org changes nothing,
  because spaces and records are keyed by the source's own ids.

## Non-goals

- Real connectors to Slack, Google or Atlassian.
- An app screen for browsing the data (planned separately).
- Using `com.atproto.space.importSpaceMeta` / `importRepo`. Considered and
  set aside for now; see Approaches.
- Removing things from an org that a later manifest no longer lists. The
  seeder only adds and updates.
- Rewriting document content so the people and company named inside it
  match the manifest. Content keeps the benchmark's names ("Redwood
  Inference", "maria (runtime)"); only permissions use manifest users.
- Personal ("My Drive") files. Only shared drives in v1.
- Creating the org, creating users, or adding users to the org. Sashank
  signs in as each `.test` user and adds them by hand. The seeder only
  assigns permissions to their DIDs.
- Registering the new collections for Search.
- Changes to pear. The seeder runs against a local pear as it is.

## Anti-goals

- Committing EnterpriseRAG-Bench document content to this repository. The
  dataset asks to be kept out of training corpora, and
  `integration/mcp-evals/ragbench/fetch-dataset.sh` already follows that.
- Writing to pear's stores directly or bypassing auth. The seeder must use
  only what a third-party connector could use.
- Permissions that are implied rather than stored. Every access decision
  must trace to a member list or a relation record in a space.

## Constraints (how pear works today)

Verified in the code on 2026-12-09; file references are starting points.

- **An org is an atgrp group and cannot act for itself.** It acts through
  a *group session*: an OAuth session a current member with the needed
  roles authorized (`internal/authn/caller_group_session.go`,
  `internal/atgrp/access.go`). The admin role grants create/update/delete
  on all space types for the group (`internal/atgrp/store.go`).
- **A CLI can be an OAuth client** using the atproto localhost client id
  (`http://localhost?redirect_uri=http://127.0.0.1:PORT/...&scope=...`,
  `internal/clientmetadata/localhost.go`, `internal/oauthserver/loopback.go`).
  Flow: PAR, `/oauth/authorize` with `login_hint=<org DID>`, the member
  enters their handle, logs in, the CLI exchanges the code at
  `/oauth/token`. DPoP is advertised but not enforced. No CLI in the repo
  does this yet; `e2e/harness/oauth.ts` is the nearest example.
- **`.test` identities** (`<name>.test` / `did:web:<name>.test`) resolve
  locally and sign in with no password (`internal/identity/test_dir.go`).
  Member DIDs are not resolved when written, so members need never sign in.
- **Scopes.** `include:network.habitat.authGroup` covers only the existing
  space types. The new types need explicit `space:<type>?...` scopes
  (grammar in `internal/scope/scope.go`).
- **Space write endpoints:** `com.atproto.space.createSpace` (JSON
  `{spaceType, skey, policy}`; `SpaceAlreadyExists` on a taken key),
  `applyWrites` (no batch cap), `com.atproto.memberspace.putMembers` (100
  DIDs per call), `network.habitat.relationship.setUserRelation` /
  `setSpaceRelation` (upserts; require manager on the target space).
- **Relation spaces** (`network.habitat.relationspace.policy`): roles
  `owner ⇒ manager ⇒ writer ⇒ reader`. A `spaceRelation` record in space B
  with `{subject: A, subjectRole, relation}` gives everyone holding
  `subjectRole` on A the role `relation` on B. `network.habitat.docs` is
  the working example (`typescript/apps/app/src/server/docs/`).
- **Org-wide inheritance has a gap:** a relation whose subject is the
  org's `org.atgrp.members` space only reaches members who have signed in
  and written a confirmation (`internal/atgrp/store.go`, `MemberSpaces`).
  This design avoids it by never relying on that relation.
- **Search** only returns collections that are defaults or registered
  for the org, so seeded records will not show up there.
- **Record lexicons are not validated server-side.**
- `api-docs/docs/guides/set-up-permissions.mdx` is out of date on
  `createSpace` input; trust the code.

## Approaches

1. **Go CLI against the public XRPC API (chosen).** An admin approves the
   org in a browser; the CLI calls `createSpace`, `putMembers`,
   `setUserRelation`, `setSpaceRelation` and `applyWrites`. Same path a
   real connector will take, plain JSON, fixed keys make re-runs safe.
2. **Same CLI, uploading with `importSpaceMeta` + `importRepo`.** One
   archive per space gives atomic full replace, closer to real sync. But
   they take signed STAR archives built for account migration, relation
   records are refused in archives so relations still need separate calls,
   and it is unconfirmed that `importRepo` accepts a group session. Worth
   revisiting when connectors need sync semantics.
3. **Server-side `pear run seed` task writing to stores.** Fastest, but
   skips the authorization step and exercises nothing a connector would
   use.

Sashank picked 1.

## Design

### Decided with Sashank

- The dataset is our own: a permission manifest plus roughly 100 sample
  documents per source taken from EnterpriseRAG-Bench.
- The dataset identifies people by email. `x@acme.com` is the member
  `x.test` (`did:web:x.test`). Any other email domain is a manifest error.
- Slack: one space per channel, with a member list.
- Google Drive: each team is its own relation space; drives and files
  inherit permissions from team spaces.
- Uploader is approach 1. The inspection screen comes later.
- The seeder does not create users or memberships; it assigns
  permissions to DIDs and Sashank adds the users to the org by hand.
- Local pear only for now.
- Lexicons go in `lexicons/` under `network.habitat.demo.*`; Sashank
  publishes them with goat.
- Space and record keys are the source's canonical ids, so a second sync
  finds the same spaces and records instead of creating new ones.
- No Search registration.

### Space model (builder's proposal, marked "my call" where Sashank has not weighed in)

All spaces are owned by the org DID. Space keys are the source's own ids
(see Keys).

| Space type | Policy | skey | Who gets access |
|---|---|---|---|
| `network.habitat.demo.team` | relation space | group id | `userRelation` per member: `manager` for leads, `reader` for members |
| `network.habitat.demo.slack.channel` | member space | Slack channel id | member list = the channel's members |
| `network.habitat.demo.gdrive.drive` | relation space | Drive id | `spaceRelation` per granted team |
| `network.habitat.demo.gdrive.sharedFile` | relation space | Drive file id | inherits from its drive, plus its own extra grants |
| `network.habitat.demo.jira.project` | relation space | Jira project key | `spaceRelation` per granted team (my call) |

- **Teams** are source-neutral so Drive and Jira share them (my call).
- **Drive/project grants** name a team and a role (`reader`, `writer`,
  `manager`). Each becomes a `spaceRelation` in the drive or project space
  with `subject` = the team space, `subjectRole` = `reader` (so the whole
  team, leads included), `relation` = the granted role.
- **Files** live in their drive's space by default. A file the manifest
  gives extra sharing gets its own `sharedFile` space with three
  `spaceRelation`s to its drive (reader→reader, writer→writer,
  manager→manager) plus a `userRelation` or team `spaceRelation` per extra
  grant (my call: a space per file only when it differs from its drive).
- **Slack public channels** list every org member; there is no separate
  "public" mechanism (my call).
- The authorizing admin gets no special access beyond what the manifest
  gives their user. The org DID, as authority, can always manage.

### Keys

Keys are what the real source would call the thing, so a later connector
syncing the same source lands on the same spaces and records (which ids
count as canonical is my call):

| Thing | Key | Example |
|---|---|---|
| Slack channel (skey) | channel id | `C04RUNTIME1` |
| Slack thread (rkey) | `thread_ts` | `1623456789` |
| Shared drive (skey) | drive id | `0AEngDriveUk9PVA` |
| Drive file (rkey, and skey of its `sharedFile` space) | file id | `1x9Fh…` |
| Jira project (skey) | project key | `INT` |
| Jira issue (rkey) | issue key | `INT-1000001` |
| Team (skey) | group id | `runtime` |

The benchmark has thread timestamps and issue keys but no channel, drive
or file ids, so the manifest supplies those. `info` records use rkey
`self`. Keys must be valid atproto record keys.

### Lexicons

Under `lexicons/network/habitat/`, following `docs.json` (a `"type":
"space"` def listing its collections) and generated with
`moon run api:generate` for Go and TypeScript.

| Space type | Record collections |
|---|---|
| `network.habitat.demo.team` | `network.habitat.demo.team.info` |
| `network.habitat.demo.slack.channel` | `network.habitat.demo.slack.channel.info`, `network.habitat.demo.slack.channel.thread` |
| `network.habitat.demo.gdrive.drive` | `network.habitat.demo.gdrive.drive.info`, `network.habitat.demo.gdrive.file` |
| `network.habitat.demo.gdrive.sharedFile` | `network.habitat.demo.gdrive.file` |
| `network.habitat.demo.jira.project` | `network.habitat.demo.jira.project.info`, `network.habitat.demo.jira.issue` |

The lexicons are files in `lexicons/` plus generated types only. They
are not bundled into pear, and there is no permission set: the seeder
asks for explicit `space:` scopes for the five types.

Record fields come from what the benchmark documents carry:

- **`demo.slack.channel.thread`** (one record per thread, which is the
  dataset's unit): `threadTs`, `firstMessageTs`, `lastMessageTs`,
  `participants` (strings), `text`. rkey = `threadTs`.
- **`demo.gdrive.file`**: `title`, `owner`, `docType`, `path`, `createdAt`,
  `lastModified`, `collaborators`, `status`, `tags`, `linkedArtifacts`,
  `content`. rkey = the file id from the manifest.
- **`demo.jira.issue`**: `key`, `issueType`, `summary`, `status`, `priority`,
  `severity`, `createdAt`, `updatedAt`, `reporter`, `assignee`,
  `components`, `labels`, `linkedIssues`, `description`. rkey = `key`.
- **`*.info`** (rkey `self`): `name`, optional `description`; plus
  `isPrivate` for channels and `projectKey` for projects.

People fields (`owner`, `reporter`, `participants`…) are display strings
copied from the benchmark, not DIDs. Unknown source fields are dropped.
Records must stay under 1 MB.

### Dataset

`integration/demoseed/dataset/acme.yaml`, committed. Sketch:

```yaml
teams:
  - id: runtime
    name: Serving Runtime
    leads: [ava@acme.com]
    members: [maria@acme.com, ryan@acme.com]
slack:
  - id: C04RUNTIME1
    name: eng-runtime
    private: true
    members: [ava@acme.com, maria@acme.com]
    threads:
      - slack/eng-runtime/1623456789-host-edge-preparse-netcosts.json
gdrive:
  - id: 0AEngDriveUk9PVA
    name: engineering
    grants: [{team: runtime, role: writer}, {team: product, role: reader}]
    files:
      - id: 1x9FhQ2runtimePostmortem
        path: google_drive/shared_drives/engineering/serving-runtime/….json
      - id: 1b7KkP4aishaRyan1on1
        path: google_drive/shared_drives/engineering/….json
        shares: [{user: priya@acme.com, role: reader}]
jira:
  - project: INT
    name: Internal Support
    grants: [{team: it, role: writer}]
    issues:
      - jira/internal-support/INT-1000001-….json
```

There is no users list: any `x@acme.com` that appears is the DID
`did:web:x.test`, whether or not that user has been added to the org yet.

Size for v1 (my call): about 12 users, 4 teams, 6 channels, 4 drives, 2
projects; ~100 threads, ~100 files, ~100 issues. The permissions should be
chosen so the demo has clear contrasts: at least one private channel, one
drive two teams see at different roles, one individually shared file, and
one user who is in no team.

Document paths are relative to `generated_data/sources/` in
EnterpriseRAG-Bench at the commit already pinned in
`integration/mcp-evals/ragbench/fetch-dataset.sh`. Content is fetched at
run time into a cache directory outside the repo; only the files the
manifest names should be downloaded (the full sources are ~2 GB).

### The CLI

Lives in the `integration` Go module at `integration/demoseed`, run as
`go run ./demoseed -pear <url> -org <handle-or-did> [-dataset <dir>]`.

Steps, in order:

1. Load and validate the manifest: non-`acme.com` emails, unknown teams or roles,
   duplicate keys and missing dataset files are errors before any write.
2. Authorize: start a loopback listener, print (and try to open) the
   authorize URL for the org, wait for the redirect, exchange the code.
   The person signs in as a `.test` member who is an org admin. Requested
   scopes: full record and manage access to the five new space types and
   the relationship RPCs. The token stays in memory.
3. Create team spaces and their `userRelation`s.
4. Create channel spaces, set member lists, write `info`.
5. Create drive, shared-file and project spaces, their relations, `info`.
6. Upload records with `applyWrites`, batched per space.
7. Print a summary: spaces created or already present, records written.

Re-runs (my call): "changes nothing" means no new writes, not just the
same end state. `SpaceAlreadyExists` counts as present. Identical record
puts are already no-ops in the store. `setUserRelation` and
`setSpaceRelation` stamp a new `createdAt` on every call, so the seeder
reads existing members and relations (`listMembers`, `listRelations`)
and writes only what differs. A failed run can simply be run again.

### Running it

The org must exist and the person running the seeder must be an admin of
it. For a fresh local environment: sign in to the app as `<admin>.test`,
create the group, run the seeder and approve as that user, then sign in
as the other `.test` users and add them to the org. Order does not
matter: permissions are stored against DIDs either way. The README for
the tool documents this.

### Testing

- Unit tests for manifest validation and for the mapping from a manifest
  plus source documents to the planned spaces, relations and records.
- One end-to-end test against a local pear with a tiny manifest and
  fixture documents written for the test (not benchmark content): seed,
  then assert that a member can read the spaces they should, cannot read
  the ones they should not, that team-inherited and per-file access work,
  and that a second run makes no changes (space revisions unchanged).
- The end-to-end test is run on demand like the rest of `integration/`,
  not gated in `moon ci` (my call).

## Left to the builder

- Exact scope strings.
- OAuth client details (PKCE, port choice, how the admin step is driven in
  the end-to-end test).
- Go package layout, whether to reuse `ragbench/corpus` or read the JSON
  files directly, and how the selective fetch is done.
- Picking the actual users, teams, source-style ids and ~300 documents
  for `acme.yaml`.
- Batch sizes and progress output.

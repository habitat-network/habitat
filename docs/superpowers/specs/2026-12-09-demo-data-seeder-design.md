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
  creates members, spaces, permissions and records through pear's public
  XRPC API.
- Safe to re-run: a second run against the same org changes nothing.
- The seeded records are findable in Search (the only place to see them
  until an inspection screen exists).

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
- Creating the org itself. See "Running it".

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
  (grammar in `internal/scope/scope.go`), and member management needs
  `include:org.atgrp.authManageMembers`.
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
- **Search** indexes everything but only returns collections that are
  defaults or registered for the org with
  `network.habitat.search.addCollection` (admin only).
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

### Space model (builder's proposal, marked "my call" where Sashank has not weighed in)

All spaces are owned by the org DID. Space keys are fixed, taken from the
manifest, so re-runs find the same spaces.

| Space type | Policy | skey | Who gets access |
|---|---|---|---|
| `network.habitat.team` | relation space | team slug | `userRelation` per member: `manager` for leads, `reader` for members |
| `network.habitat.slack.channel` | member space | channel name | member list = the channel's members |
| `network.habitat.gdrive.drive` | relation space | drive slug | `spaceRelation` per granted team |
| `network.habitat.gdrive.sharedFile` | relation space | file id | inherits from its drive, plus its own extra grants |
| `network.habitat.jira.project` | relation space | project key | `spaceRelation` per granted team (my call) |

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

### Lexicons

Under `lexicons/network/habitat/`, following `docs.json` (a `"type":
"space"` def listing its collections) and generated with
`moon run api:generate` for Go and TypeScript.

| Space type | Record collections |
|---|---|
| `network.habitat.team` | `network.habitat.team.info` |
| `network.habitat.slack.channel` | `network.habitat.slack.channel.info`, `network.habitat.slack.channel.thread` |
| `network.habitat.gdrive.drive` | `network.habitat.gdrive.drive.info`, `network.habitat.gdrive.file` |
| `network.habitat.gdrive.sharedFile` | `network.habitat.gdrive.file` |
| `network.habitat.jira.project` | `network.habitat.jira.project.info`, `network.habitat.jira.issue` |

The new space lexicons are also bundled into pear (`lexicons/atgrp.go`
embed, read by `internal/scope/parse.go`) together with one permission
set, `network.habitat.authConnector`, covering record and manage access
to the five types. That gives the seeder one `include:` scope and a
readable consent screen (my call). It means the target pear must be
built from this branch or later.

Record fields come from what the benchmark documents carry:

- **`slack.channel.thread`** (one record per thread, which is the
  dataset's unit): `threadTs`, `firstMessageTs`, `lastMessageTs`,
  `participants` (strings), `text`. rkey = `threadTs`.
- **`gdrive.file`**: `title`, `owner`, `docType`, `path`, `createdAt`,
  `lastModified`, `collaborators`, `status`, `tags`, `linkedArtifacts`,
  `content`. rkey = a slug of the dataset file name.
- **`jira.issue`**: `key`, `issueType`, `summary`, `status`, `priority`,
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
org: acme
users:
  - email: ava@acme.com
    name: Ava Chen
teams:
  - slug: runtime
    name: Serving Runtime
    leads: [ava@acme.com]
    members: [maria@acme.com, ryan@acme.com]
slack:
  - channel: eng-runtime
    private: true
    members: [ava@acme.com, maria@acme.com]
    threads:
      - slack/eng-runtime/1623456789-host-edge-preparse-netcosts.json
gdrive:
  - drive: engineering
    grants: [{team: runtime, role: writer}, {team: product, role: reader}]
    files:
      - path: google_drive/shared_drives/engineering/serving-runtime/….json
      - path: google_drive/shared_drives/engineering/….json
        shares: [{user: priya@acme.com, role: reader}]
jira:
  - project: INT
    name: Internal Support
    grants: [{team: it, role: writer}]
    issues:
      - jira/internal-support/INT-1000001-….json
```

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

1. Load and validate the manifest: unknown emails, teams or roles,
   duplicate keys and missing dataset files are errors before any write.
2. Authorize: start a loopback listener, print (and try to open) the
   authorize URL for the org, wait for the redirect, exchange the code.
   The person signs in as a `.test` member who is an org admin. Requested
   scopes: full record and manage access to the five new space types,
   member management, the relationship RPCs, and search configuration.
   The token stays in memory.
3. Add every manifest user as an org member (a `org.atgrp.membership`
   record keyed by their DID, `member` role).
4. Register the new record collections for search.
5. Create team spaces and their `userRelation`s.
6. Create channel spaces, set member lists, write `info`.
7. Create drive, shared-file and project spaces, their relations, `info`.
8. Upload records with `applyWrites`, batched per space.
9. Print a summary: spaces created or already present, records written.

Re-runs (my call): "changes nothing" means no new writes, not just the
same end state. `SpaceAlreadyExists` counts as present. Identical record
puts are already no-ops in the store. `setUserRelation` and
`setSpaceRelation` stamp a new `createdAt` on every call, so the seeder
reads existing members and relations (`listMembers`, `listRelations`)
and writes only what differs. A failed run can simply be run again.

### Running it

The org must exist and the person running the seeder must be an admin of
it. For a fresh environment: sign in to the app as `<admin>.test`, create
the group, then run the seeder and approve as that user. The README for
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
  not gated in `moon ci` (my call). Search visibility is checked by hand
  and described in the tool's README rather than asserted in the test.

## Left to the builder

- Exact scope strings and the precise membership-write call for a group
  session; whether seeded members also need an explicit role record.
- OAuth client details (PKCE, port choice, how the admin step is driven in
  the end-to-end test).
- Go package layout, whether to reuse `ragbench/corpus` or read the JSON
  files directly, and how the selective fetch is done.
- Picking the actual users, teams and ~300 documents for `acme.yaml`.
- Batch sizes and progress output.

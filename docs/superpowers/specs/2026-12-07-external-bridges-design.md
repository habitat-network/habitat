# Bridges: external systems into group spaces with mirrored permissions — design

Status: draft for review, 2026-12-08. Nothing is built.

## Intent

A group's data lives in many systems (Slack, Google Drive, Gmail, Notion, ...).
We want **bridges** that crawl those systems into atproto records in spaces
owned by the group, so that members can build apps on top with ordinary atproto
space sync. Each member must see through Habitat exactly what they could see in
the source system, and that must stay true as source permissions change.

To do that, Habitat has to know which group member an external identity
(an email, a Slack user id) belongs to.

## Goals

1. A connector contract that a new source can implement without knowing how
   spaces, policies or sync work.
2. Source permissions are mirrored into **space policies**, and re-synced on
   their own schedule, apart from content.
3. Each connector picks the space policy that fits the semantics of its data.
4. External identities map to member DIDs through records and attestations.
5. A durable job runner (River) for crawl, prune and permission sync.
6. Bridged records appear in the existing sync stream and search with no
   special casing.

## Non-goals (this design)

- Writing back to the source system. Bridges are one-way, source to Habitat.
- Live relay of chat in both directions (what Colibri's bridge does).
- A connector SDK for third parties running outside pear.
- Replacing `mcpsearch`'s live search. Both stay.
- `managedspace` as a target policy (see Approaches).

## Anti-goals

These make the system a failure even if it otherwise works:

- A member can read something through Habitat that they cannot read in the
  source. **Every uncertain case must fail closed.**
- A person who is not a member of the group gains access because their email
  is on a source ACL.
- Bridge spaces and roles flood the group's own role list and space index.

## References

| Reference | What we take from it |
| --- | --- |
| `external/atproto-proposals/0016-permissioned-data` | The rules we must live inside. Access is all-or-nothing per space (L721). A write is attributed to the repo's owner (L730), so a bridge can only write into the authority's own repo. The authority is always a reader and writer (L865, L664). The protocol carries no member list (L65). Revocation is by short credential expiry (L344-348); synced copies are purged only on space deletion (L624-628). Space type is the OAuth consent boundary (L105-107). Record value max 1 MiB (L540-546). |
| `external/onyx/backend/onyx/connectors` (MIT) | The connector contract: `interfaces.py` (load, poll, checkpointed, slim listing), `models.py` (`Document`, `SlimDocument`, `HierarchyNode`, `ConnectorFailure`, checkpoints), `access/models.py` (`ExternalAccess`: emails, group ids, public flag), `credentials_provider.py`, `registry.py`. |
| `external/onyx/backend/ee/onyx/external_permissions`, `ee/onyx/db/external_perm.py` (**enterprise licence, not MIT**) | Read for ideas only; no code is copied or ported. See "Ideas taken from Onyx's permission sync" below. |
| `colibri-social/api` `packages/bridge-core`, `packages/community/src/bridges.ts` | The space owner writes; the remote author is an attribution field, trusted only on records the owner wrote. The bridge's authorization is a record in the owner's config space. Deterministic rkeys plus a durable remote↔record map. Optional capability interfaces. Backfill as a bounded, resumable job. Colibri does not mirror permissions at all, so that part has no precedent there. |

## Constraints found in Habitat today

- **Permissions are per space.** No per-record ACLs exist anywhere.
- **Five policies** (`internal/spacepolicy/*`): `personalspace` (authority
  only), `memberspace` (host-kept list of DIDs with read/write),
  `relationspace` (OpenFGA relations, can inherit from another space or from a
  group's members space), `org.atgrp.policy` (grants per group role), and
  `managedspace` (asks an external app on every check).
- **atgrp limits:** at most 100 role grants per space and 100 roles per
  member, role ids match `^[a-z-]{3,512}$`, roles are group-wide, and every
  group mutation takes the per-group lock (`WithGroupTx`).
- **Discovery gap:** `listSpaces` returns only spaces the caller has written
  to. A read-only member cannot find a bridged space that way.
- **Email mapping today:** `emaildomain.member_emails` holds one email per
  DID, only for the org's mapped domain.
- **Credentials today:** `mcpgateway` holds third-party OAuth tokens per
  member for MCP endpoints. No org-level source credential exists.
- **Jobs today:** `internal/jobs` wraps River on pear's own database
  (Postgres in production, SQLite for development and tests, where River's
  support is experimental). It has one default queue, `AddWorker`,
  `Insert` / `InsertTx` on a GORM transaction, and a UI at `/riverui`.
  `repoupdate` and `notify` already run on it. It does not yet expose named
  queues or periodic jobs.
- **Storage:** GORM on Postgres and SQLite, both required. Blobs max 5 MiB.

## Approaches

**A. One fixed mapping.** Every permission scope becomes a group-owned
`memberspace` with an explicit reader list. Simple, no caps. But it throws away
semantics: "everyone in the org" becomes a list to maintain per space, a
folder's inheritance is flattened, and nothing is expressed in group roles.

**B. Connectors declare the access shape; the engine applies the policy.**
(chosen) A connector tags each scope with one of a small set of access shapes.
Each shape maps to one policy. The engine owns space creation, policy writes,
ordering and failing closed. Connectors choose the policy by choosing the
shape, and can still override the policy kind where two fit.

**C. Connectors create spaces and write policies themselves.** Most freedom,
but every connector re-implements the ordering and fail-closed rules, and one
connector bug becomes a leak.

Chosen: **B**, as decided in conversation: each connector represents
permissions its own way and picks the policy from the semantics of the data,
and bridged records live in the group's repo. B gives connectors that choice
while keeping the anti-goals enforced in one place.

`managedspace` was considered as a sixth target ("ask the bridge live"). It is
left out: its audience is invisible to search (`Readers()` is empty) and every
read would depend on the source being up.

## Design

### Vocabulary

- **Connector**: code for one source type (`slack`, `gdrive`).
- **Connection**: one installed, credentialed instance of a connector for one
  group. Example: "Acme's Slack workspace".
- **Scope**: the connector's unit of permission. Everything in one scope has
  the same audience. One scope is one space. Examples: a Slack channel, a
  Drive shared folder, a Drive file with its own sharing.
- **Item**: one piece of content in a scope. One item is one or more records.
- **Principal**: who a source ACL names: an email, an external account id, an
  external group id, or "the whole organization".

### Where data lives

- The **authority** of every bridged space is the group DID. pear hosts it.
- Every bridged record is written into **the group's own repo** in that
  space, through `spaces.Store.ApplyWrites` as trusted host code.
- The original author is an **attribution field** on the record (below), with
  the member's DID filled in when the identity resolves.
- **Space type** is a per-connector, per-kind NSID, for example
  `network.habitat.bridge.slack.channel` or
  `network.habitat.bridge.gdrive.folder`. Because type is the consent
  boundary, an app can ask for "this group's Slack channels" and nothing else.
- **skey** is derived from the connection and the scope's external id:
  base32 of `sha256(connectionID || 0x00 || scopeExternalID)`. It never
  changes when the scope is renamed or its permissions change.

### Connector contract

Go, in-process, under `internal/bridge/connector`. Modeled on Onyx's MIT
interfaces, with Colibri's optional-capability pattern.

```go
// Every connector.
type Connector interface {
    Source() string                       // "slack"
    SpaceTypes() []syntax.NSID            // space types it creates
    Validate(ctx context.Context) error   // credentials and config work
}

// Content, resumable. Yields scopes before the items inside them.
type Crawler interface {
    Crawl(ctx context.Context, w Window, cp Checkpoint) iter.Seq2[Event, error]
}

// Cheap listing of every live item id and its scope. Used to detect
// deletions and items that moved between scopes.
type Lister interface {
    List(ctx context.Context, cp Checkpoint) iter.Seq2[SlimItem, error]
}

// Permissions only, no content. Runs more often than Crawl.
type AccessSyncer interface {
    SyncAccess(ctx context.Context, cp Checkpoint) iter.Seq2[ScopeAccess, error]
}

// External groups: group id -> member principals.
type GroupSyncer interface {
    SyncGroups(ctx context.Context) iter.Seq2[ExternalGroup, error]
}

// External accounts: account id -> email, for sources that do not use
// emails on ACLs (Slack user ids).
type AccountSyncer interface {
    SyncAccounts(ctx context.Context) iter.Seq2[ExternalAccount, error]
}

// Push from the source (webhooks, event APIs). Later phase.
type EventReceiver interface {
    HandleEvent(ctx context.Context, raw []byte) ([]Event, error)
}
```

`Event` is one of `Scope`, `Item`, `ItemDeleted`, `Failure` or
`CheckpointSaved`. A `Failure` names the item or the scope and time range that
was missed, as in Onyx's `ConnectorFailure`, so one bad item does not stop a
run.

```go
type Scope struct {
    ExternalID string
    Type       syntax.NSID   // space type
    Name       string
    Parent     string        // external id of a parent scope, optional
    URL        string
    Access     Access
}

type Item struct {
    ExternalID string
    Scope      string        // external id of its scope
    Records    []Record      // collection, rkey seed, value
    Blobs      []Blob
    UpdatedAt  time.Time
}
```

Connectors receive credentials through a `CredentialsProvider` that refreshes
tokens under a lock and persists the refreshed value, as Onyx's does.

### Access shapes and the policy each one maps to

`Access` is a closed set. This is how a connector "picks the policy".

| Shape | Meaning in the source | Policy | How the engine applies it |
| --- | --- | --- | --- |
| `Nobody{}` | Crawled, but no member may read it (unshared, quarantined, suspended). | `personalspace` | Authority only. |
| `Members{Readers []Principal}` | An explicit set of people and groups. Slack private channel or DM; a Drive file shared with named people. | `memberspace` | Principals are expanded to member DIDs; `memberspace/manager.PutMembers` / `RemoveMembers` with read only. |
| `Org{Roles []string}` | Everyone who has an account in the source, or members holding an admin-mapped group role. Slack public channel; "anyone at acme.com". | `org.atgrp.policy` | One read grant per role; empty `Roles` means the **connection role** (below). |
| `Inherit{From string, Plus []Principal}` | Same audience as a parent scope, plus optional extras. Drive file in a shared folder; a Confluence page in a space. | `relationspace` | A space-to-space reader relation to the parent scope's space (`perms.Store.SetSpaceRoleRelation`), plus direct user relations for `Plus`. |
| `Public{}` | Readable by anyone on the internet in the source. | `memberspace` with `publicRead` | Only when the connection's admin has turned on "mirror public data". Off by default; then it is treated as `Org{}`. |

Rules:

- **No write grants.** Bridged spaces are read-only for members. Only the
  group writes.
- **`Org{}` means "has an account in the source", not "is in the group".**
  The group's default `member` role is held by every member, including people
  with no Slack account. So each connection gets exactly **one
  bridge-managed group role**, the connection role (id `bridge-` plus a
  letters-only encoding of the connection id, to fit `^[a-z-]{3,512}$`). It
  has no permissions. The engine assigns it to each member who has a
  resolved, active, full (non-guest) account in that source, and removes it
  when that stops being true. `Org{}` grants read to that role.
- **Otherwise bridges never create roles.** A connection's config holds an
  optional admin-made map "external group id → existing group role". An
  external group with no mapping is expanded to its members and the scope
  becomes `Members`. One role per connection keeps bridges well inside the
  100-role caps.
- **`Inherit` needs the parent to be a relationspace.** A connector that uses
  `Inherit` declares its container scopes with shape `Members` or `Org` and
  the override `PolicyHint: relationspace`. Relations cannot express group
  roles, and relationspace `Readers()` does not report members reached
  through the members-space relation (`perms/store.go:482-506`), which would
  hide them from search. So on a relationspace the engine always **expands
  the audience to direct user relations**: for `Org{}`, one per holder of the
  connection role (or of the mapped roles). The `bridge.resolve` job keeps
  them current. Fixing `perms` so role audiences work natively is out of
  scope.
- **Link sharing is not an audience.** "Anyone with the link" is not
  discoverable in the source, so it does not widen access. It maps to the
  shape the item would have without the link.
- **Changing shape.** A scope may change shape (a Slack channel goes
  private). The space and its skey stay; the engine replaces the policy.
  `spacepolicy.Lifecycle.SetPolicy` must support moving between these four
  policy kinds on a group-owned space from trusted code. Today it rejects
  atgrp, so this is a required change. A kind change must **explicitly
  revoke everything the old kind granted** (member list, published member
  records, FGA reader tuples, role grants) before the new policy is applied.
  Today memberspace's `Discard` leaves the reader tuples its manager wrote
  (`memberspace/publisher.go:66-86`), so replacing the policy alone would
  keep old readers.
- **Admins get no back door.** Today a group admin's session can read, write
  and re-policy any space the group owns (`atgrp/store.go:30-41`,
  `authn/caller_group_session.go:80-93`). For space types under
  `network.habitat.bridge.*`, group sessions are denied read, write and
  policy changes; only the engine, as trusted host code, touches them. An
  admin sees a private channel only if the source says they are in it.
  *(Open: see Questions.)*

### Identity: mapping external accounts to members

Two record types, both written by the group into a group-owned space
`network.habitat.identity/self`. The space uses `org.atgrp.policy` with read
for the group's admin role only, because it holds emails.

- **`network.habitat.identity.link`** — an attestation by the group that an
  external identity belongs to a member.

  ```json
  {
    "subject": "did:web:...member",
    "identity": { "kind": "email", "value": "ana@acme.com" },
    "attestation": {
      "method": "oidc | oauth | domain | admin",
      "issuer": "https://accounts.google.com",
      "attestedBy": "did:...admin (admin method only)",
      "at": "2026-12-07T00:00:00Z"
    }
  }
  ```

  `identity.kind` is `email` or `account`; an account carries `source` and
  `externalId` (`slack`, `U123`). Methods:

  | Method | Evidence |
  | --- | --- |
  | `oidc` | The member signed in with an IdP that returned this verified email. Written on every Google sign-in. |
  | `oauth` | The member connected this account through `mcpgateway` and the provider reported it as theirs. |
  | `domain` | The email is in the org's mapped domain and the DID was minted for it by `identity.EmailResolver`. Lets us grant access before first sign-in. |
  | `admin` | A group admin asserted the mapping. Recorded with the admin's DID. |

- **`network.habitat.identity.claim`** — optional, written by the member in
  their own repo in the same space once write is granted to them for that
  collection. It lets a member with their own atproto account propose a link
  that an admin then attests. Later phase.

A member may have many links. The group's attestation is the only thing the
engine trusts. A table `identity_links (group, kind, source, value, did)` is a
derived index of these records, rebuilt from them, used for lookups in both
directions. `emaildomain.member_emails` stays as is and feeds `domain` links.

**Resolving a principal:**

1. `account` → email through the connection's synced accounts, when the
   source reports a verified email; otherwise only a direct `account` link.
2. `email` or `account` → DID through `identity_links`.
3. For an unlinked email in the mapped domain, mint the DID
   (`ResolveEmailIdentity`) and write a `domain` link.
4. Anything still unresolved is stored as a **pending principal** on the
   scope. It grants nothing.
5. A resolved DID is granted access only while it is a **member of the
   group**. Non-members stay pending.

When a link is written or a membership is created, a job re-resolves every
scope that has that principal pending. When a link or membership is removed,
the same job revokes.

### Records

Shared lexicons under `network.habitat.bridge`, so apps can read any source
without knowing it; a connector may also emit its own collections.

- `network.habitat.bridge.document` — `title`, `text` (markdown, may be
  truncated), `truncated`, `file` (blob, optional), `mimeType`, `url`,
  `createdAt`, `updatedAt`, `origin`.
- `network.habitat.bridge.message` — `text`, `replyTo`, `thread`,
  `createdAt`, `editedAt`, `attachments`, `origin`.
- `network.habitat.bridge.defs#origin` — on every bridged record:
  `connection` (rkey of the connection record), `source`, `externalId`,
  `url`, `author { externalId, name, did? }`. Consumers must honour `origin`
  only on records in the group's own repo, as Colibri does.
- `network.habitat.bridge.scope` — one record with rkey `self` in each
  bridged space: `name`, `url`, `source`, `parent`. Lets an app label a space
  after syncing it.

Record keys are deterministic: messages use a TID derived from the creation
time with clock id seeded by `sha256(connection, externalId)` (Colibri's
`tidAt`), so they sort by time; documents use base32 of the same hash.
Re-crawling writes the same key.

Size: record values over the 1 MiB limit have `text` truncated and
`truncated: true`; the `url` points at the source. Files over 5 MiB are not
copied; the record carries extracted text and the link. A connector helper
clamps field lengths to the lexicon limits (Colibri's `fit`).

### Connection record and credentials

- `network.habitat.bridge.connection` — written by the group into its members
  space when an admin installs a connector: `source`, `name`, `config`
  (non-secret), `enabled`, `accessMode`, `mirrorPublic`, `roleMap`,
  `createdBy`. It is the
  visible, revocable authorization. Deleting it or setting `enabled: false`
  stops the connection; deleting it also deletes every space it created.
- Secrets never go in records. Table `bridge_connections` holds
  `credentials_enc` (`encrypt.EncryptCBOR`), status and schedule.
- Org-level credentials are obtained by an admin install flow per connector
  (OAuth app install for Slack; a service account with domain-wide delegation
  or an admin OAuth grant for Google). The OAuth client plumbing in
  `mcpgateway` presets is reused where the provider is the same.

### Engine state

Under `internal/bridge`, GORM, both dialects.

| Table | Purpose |
| --- | --- |
| `bridge_connections` | Connection id, group, source, encrypted credentials, status, schedule, last runs. |
| `bridge_scopes` | Connection, external id, space URI, shape, policy kind, access hash, parent, state (`active`, `suspended`, `deleting`), `access_synced_at`. |
| `bridge_scope_principals` | Scope, principal, resolved DID or null (pending). Indexed by principal for re-resolution. |
| `bridge_groups`, `bridge_group_members` | External group id → member principals, with a generation column for mark-and-sweep. |
| `bridge_accounts` | External account id → email, per connection. |
| `bridge_items` | Connection, external id, scope, collection, rkey, content hash, generation. Unique on (connection, external id) and on (space, collection, rkey). |
| `bridge_checkpoints` | Connection, job kind, opaque checkpoint JSON. |
| `identity_links` | Derived index of link records. |

### The invariants (how it fails closed)

1. **Policy before content.** A scope's space is created with its resolved
   policy before any record is written into it. An item whose scope the
   engine has not seen is not written.
2. **Unknown means nobody.** A scope whose access could not be read is
   created as `Nobody`. A principal that does not resolve grants nothing.
3. **Narrow first.** On an access change, removals are applied before
   additions, and before any content job for that scope runs.
4. **Moves are delete-then-create.** If an item's scope changes, the record
   is deleted from the old space, then created in the new one.
5. **Stale access suspends.** If a scope's access has not been confirmed
   within the connection's `maxAccessStaleness` (default 24 h), the scope is
   set to `suspended`: every grant is revoked in place (members removed,
   relations deleted, role grants dropped) without changing the policy kind.
   The next successful sync restores them from `bridge_scope_principals`.
   The same happens to every scope when the connection's credentials stop
   working.
6. **Gone means deleted.** A scope the source no longer returns, or that the
   connection lost access to, has its space deleted after a full listing
   confirms it. Syncers get `SpaceDeleted` and must drop their copies.
7. **Never wider than the group.** Only group members are granted. Leaving
   the group removes every bridge grant through the same re-resolution job.
8. **`Org` rides on the connection role.** On atgrp spaces, `Org` access
   needs no per-space fan-out: it is correct as soon as the member's role
   assignment changes. On relationspaces it is expanded, so it follows the
   `bridge.resolve` job.

**Stated limit.** Revocation reaches a member's apps within one access-sync
interval plus the space credential lifetime. Habitat can revoke a credential
only by `(space, jti)` and keeps no map from a reader to their issued
credentials, so there is no per-reader revocation; building one is out of
scope. Instead, credentials for `network.habitat.bridge.*` space types are
issued with the proposal's 10-minute default lifetime rather than the
60-minute maximum. Worst case is therefore about 20 minutes at default
cadence. Data an app has already synced is not recalled, which is the
proposal's own stance (0016 L1009-1013). Admins see this in the connection's
settings.

### Scale

One space per DM and per individually shared file means a group can own very
many bridged spaces. The design target is **100,000 bridged spaces per
group** *(open: see Questions)*. Two existing paths walk every space the
group has written to and must be changed in phase 1 so they skip or index
bridge space types: `AuthorizeGroupScopes` at group-token issuance
(`atgrp/access.go:222-237`) and writer reconciliation on a role change under
the group lock (`atgrp/writes.go:47-57`). Bridged spaces have no member
writers, so reconciliation has nothing to do there. Connectors should also
prefer the coarsest scope that is still exact.

### Ideas taken from Onyx's permission sync

Onyx's permission sync is under its enterprise licence. We read it for how
it is shaped and wrote our own design; nothing is copied. What we adopt, and
where we differ:

| Onyx does | Here |
| --- | --- |
| Permissions sync on their own schedule through a slim listing, apart from content (`DocSyncConfig.doc_sync_frequency`). | `AccessSyncer` and the `bridge.access` job. |
| Some sources also read access on every content run, because new content can change who may read it (`every_index_should_sync`). | `Crawl` always yields a `Scope` with its `Access` before the items in it, so content never lands under an older audience. |
| A document already stored but missing from the new listing is set to private at once (`generic_doc_sync`); deletion is the pruning job's work. | A scope missing from an access sync has its grants revoked at once; its space is deleted only when `bridge.prune` confirms it is gone (invariant 6). |
| External groups are stored as "group id → member emails" and replaced by mark-stale, upsert, delete-stale (`upsert_external_groups`). | `bridge_groups` with a generation column. The sweep runs only after a sync that completed. |
| A group sync has a hard deadline and fails as a whole when more than a set fraction of groups could not be read (`MAX_FAILED_ENTITY_FRACTION`), instead of applying a partial picture. | Same rule for `bridge.access` and `bridge.groups`: a run that passes its deadline or its failure fraction applies **removals only** and sweeps nothing. |
| Writes from a sync attempt are fenced by the attempt's lease, so a worker that lost its lease cannot write stale permissions. | Every engine write checks the job's lease in the same transaction. |
| When the API returns no permissions for a Drive file, access falls back to the crawling user only. | Stricter: the scope is `Nobody`. |
| Each connection has an access type: public to all users, private to chosen groups, or synced from the source. | A connection has `accessMode`: `mirror` (this design), `org` (every scope is `Org{}`; for sources with no useful permissions, like a public wiki), or `admins` (every scope is `Nobody`; a dry run before turning mirroring on). |
| Drive inheritance is modelled by using the parent folder id and the shared drive id as group ids on the document. | The `Inherit` shape on relationspace. |
| An "anyone" share makes a document public, through groups flagged `gives_anyone_access`. | Differs: link sharing does not widen access; `Public` is opt-in. |
| Sources that cannot list permissions are filtered after the search by asking the source (`CensoringConfig`). | Not adopted, for the same reason as `managedspace`: sync consumers hold the data, so there is no query to filter. Such sources use `accessMode: admins` or are not bridged. |
| Unknown emails on an ACL get placeholder users, so access is ready when they sign up. | The `domain` link method and pending principals. |

### Jobs

Bridge jobs run on the existing `internal/jobs` queue (River). Each job kind
is a `river.JobArgs` with a `river.Worker`, registered with `jobs.AddWorker`
where pear builds its queue, as `repoupdate` and `notify` do. Jobs caused by
a write (a link record, a membership change) are inserted with
`Queue.InsertTx` in that write's transaction.

`internal/jobs` needs two small additions, as options on `jobs.New`:

- **Named queues** with their own worker limits: `bridge_access` (permission
  and identity work) and `bridge_content` (crawl, backfill, prune), so a
  backfill cannot starve a permission sync or pear's existing jobs on the
  default queue.
- **Periodic jobs** (`river.PeriodicJob`), for the scheduler tick.

What River gives us that the design needs:

- Durable jobs with leases, retries with backoff, and a rescuer for jobs
  whose worker died.
- **Unique jobs**, for de-duplication (one `bridge.access` per connection).
- **Snooze**, for a source rate limit (`Retry-After`), without spending an
  attempt.
- **Periodic jobs** with leader election, so the schedule runs once however
  many pear processes there are.
- **Enqueue inside the caller's transaction**, so "link written" and
  "`bridge.resolve` enqueued" commit together.
- Queues with their own concurrency, so access jobs are not starved by a
  backfill.

What we add on top: per-connection serialisation (one access or content job
per connection at a time, access first), which River does not do natively.
The handler takes a Postgres advisory lock on the connection id and snoozes
if it is held.

Scheduling: one periodic job, `bridge.schedule`, runs every minute and
inserts whatever is due for each connection as a unique job, from the
cadence and last-run columns in `bridge_connections`. Cadences therefore
live in our table, per connection, and not in River's static periodic list.

Workers run inside pear with the rest of the queue. Jobs and failures are
visible in `/riverui`; the admin UI shows the per-connection view.

Onyx, for comparison, uses Celery with a Redis broker: a beat process
enqueues "check for X" tasks every 15-30 seconds, several worker pools
(`light`, `heavy`, `docfetching`, ...) run them, Redis holds locks and
fences, and Postgres holds attempt rows. We get the same roles from River
with no broker and no second datastore.

**Database.** Production is Postgres. On SQLite (development and tests)
the per-connection lock has no advisory locks, so it falls back to a
conditional update on a `locked_until` column in `bridge_connections`; the
builder may use that one mechanism on both dialects. If SQLite is later
removed from pear, the bridge needs one migration set instead of two and no
dialect branches.

Alternatives not chosen: a hand-rolled queue generalising
`space_repo_updates` (we would rebuild what River has), and Temporal or
similar (a service to operate).

| Job kind | Does | Default cadence |
| --- | --- | --- |
| `bridge.access` | `AccessSyncer` → diff against `bridge_scopes` → apply policy changes. `group_key` = connection, runs ahead of content jobs. | 10 min |
| `bridge.groups` | `GroupSyncer` and `AccountSyncer`, mark-and-sweep, then re-resolve affected scopes. | 30 min |
| `bridge.crawl` | `Crawler` over the window since the last checkpoint. Writes in batches, saves the checkpoint per batch. | 15 min |
| `bridge.backfill` | First full crawl. Admin-started, resumable, lower priority, reports progress. | once |
| `bridge.prune` | `Lister` → delete records and spaces for items and scopes that are gone, apply moves. | 24 h |
| `bridge.resolve` | Re-resolve scopes for one principal or one member. Enqueued on link and membership changes. | on event |
| `bridge.teardown` | Delete all spaces and state for a removed connection. | on event |

Cadences are per connector defaults, overridable per connection.

### How members and apps find and read bridged data

- **Read path is unchanged.** Apps get a space credential and sync, or
  subscribe to `network.habitat.space.subscribe` filtered by collection. The
  stream already authorizes each event per subscriber.
- **Discovery.** New query `network.habitat.bridge.listSpaces` returns the
  bridged spaces the caller can read, filterable by connection and space
  type, with name and URL. It is answered from `bridge_scopes` joined to the
  caller's resolved grants and group roles. This closes the gap that
  `listSpaces` only shows spaces the caller has written to.
- **Scopes.** An app asks for
  `space:network.habitat.bridge.slack.channel?authority=<group>&action=read`.
- **Search.** Writes go through `spaces.Store`, so the search indexer sees
  them through `Notifier`. `memberspace`, `relationspace` and atgrp all
  report `Readers()`, so results are filtered correctly. The bridge
  collections are added to the default indexed set in `searchconfig`.
- **Admin UI.** Install a connector, see connection health, last runs,
  failures, pending principals (source identities that match no member), and
  suspended scopes.

### Worked examples

**Slack.** Scope = channel or conversation.

| Slack | Shape | Policy |
| --- | --- | --- |
| Public channel | `Org{}` | atgrp, default member role |
| Private channel, group DM, DM | `Members{account ids}` | memberspace |
| Slack Connect channel | `Members{}` of our workspace's members only | memberspace |

`AccountSyncer` maps Slack user ids to emails from `users.list`. Messages are
`bridge.message` records; files are `bridge.document`.

**Google Drive.** Scope = the nearest container whose sharing differs from
its parent.

| Drive | Shape | Policy |
| --- | --- | --- |
| Shared drive, or a folder with its own sharing | `Members{users, groups}` or `Org{}`, hint `relationspace` | relationspace |
| File or folder with no sharing of its own | no new scope; items go in the container's scope | — |
| File with extra people beyond its folder | `Inherit{folder, Plus}` | relationspace |
| Unshared file in someone's My Drive | `Members{owner}` | memberspace |
| "Anyone at acme.com" | `Org{}` | atgrp |
| "Anyone with the link" | ignored | — |

`GroupSyncer` expands Google Groups to member emails.

## Questions for the reviewer of this document

1. **Admins and bridged spaces.** The design denies group-admin sessions any
   access to bridged spaces, so a DM stays private from admins. The
   alternative is to accept that admins can read everything a connection
   crawls, which is simpler and matches what a Slack or Workspace admin can
   often export anyway.
2. **Scale target.** 100,000 bridged spaces per group is an assumption. A
   much lower target would let phase 1 skip the two reworks above.

## Phasing

Each phase is its own plan.

1. The `internal/jobs` additions, the engine tables, the connector contract, the access
   shapes for `Nobody` / `Members` / `Org`, and a fake in-memory connector
   with tests that prove each invariant.
2. Identity link records, the derived index, resolution, and the `oidc` and
   `domain` methods; `bridge.listSpaces`.
3. Slack connector, connection record, admin install flow and UI.
4. `Inherit` on relationspace, `GroupSyncer`, Google Drive connector.
5. `EventReceiver` (webhooks), `oauth` and `admin` link methods, member
   claims.

## Left to the builder

- Exact Go type names and package split under `internal/bridge`.
- The shape of the named-queue and periodic-job options on `jobs.New`.
- How `Lifecycle.SetPolicy` is opened up for policy-kind changes.
- Whether group-owned `memberspace` and `relationspace` spaces are created
  through `spacepolicy.Lifecycle` directly or through a new trusted method on
  `atgrp.Store` (today `atgrp.Store.CreateSpace` accepts only atgrp policy).
  Either way they must stay out of the `org.atgrp.space` index.
- Text extraction for Drive file types.
- Metrics and log fields, following `internal/telemetry`.

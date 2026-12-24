# Connectors phase 2: SDK, test kit and reference connector — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A TypeScript connector SDK on Cloudflare Workers, a test kit, and a
reference connector that mirrors a fake chat source into pear end to end:
source changes appear as records in pear, and channel membership appears as
memberspace readers.

**Architecture:** One Worker per connector. Two Cloudflare Queues (`access`,
`content`) carry "go look at X" messages; consumers read the source and write
to pear. One Durable Object per group holds the group's OAuth session (all
pear calls go through it, so refresh tokens rotate in one place) and the
connector's state in SQLite: settings, the set of known items, crawl
bookkeeping and access generations. Handlers are plain functions over a
`GroupContext` interface, so the test kit runs them in Node against an
in-memory pear and the Worker runs them against the real one.

**Tech Stack:** TypeScript, Cloudflare Workers, Durable Objects (SQLite),
Queues, Cron Triggers, wrangler (same major as `typescript/apps/app`),
`@atproto/oauth-client` via `typescript/internal/src/oauthClient`, vitest,
Node 22 `node:sqlite` for tests, Playwright e2e in `e2e/`.

**Spec:** `docs/superpowers/specs/2026-12-15-external-connectors-design.md`.
Findings: `docs/superpowers/plans/2026-12-16-connectors-findings.md`.

## Global Constraints

- Content work never sets readers; access work never writes records. Both may
  create a space, always as a memberspace with no members.
- Records and readers are removed only by a crawl that finished, or by an
  event whose re-read of the source says the item is gone.
- A failed access sync leaves the space's readers as they were.
- A source user with no member DID gets nothing.
- Every handler is idempotent and bounded to one page or one item.
- Queue messages name what to look at, never what to write.
- Space types and collections of the reference connector:
  `network.habitat.connector.reference.channel` (space, skey = channel id),
  `network.habitat.connector.reference.message` (record, rkey = message id).
- Every channel is a memberspace (findings 7).
- The SDK depends on no pear Go code; only XRPC over HTTP.
- No platform limit is quoted without checking Cloudflare's documentation.
- `.claude/rules/ts-frontend.md` and `typescript/AGENTS.md` apply.

## Review Focus

1. Two access syncs for the same channel finish out of order → the older
   result is dropped (Task 3, `access results apply newest generation only`).
2. An item created by an event while a full crawl is running, and not seen
   by that crawl → not deleted when the crawl finishes (Task 3,
   `finishCrawl keeps items remembered after the crawl began`).
3. The source answers 429 with `Retry-After: 7` → the message is retried
   after at least 7 s and nothing is written (Task 4,
   `rate limited message retries with the source's delay`).
4. A webhook with a bad signature → 401, nothing enqueued (Task 7,
   `webhook rejects bad signature`).
5. A channel becomes private and an admin-mapped member leaves it → that DID
   is removed from the space's readers after one access message (Task 6,
   `privacy change removes non-members`).

---

## File structure

```
typescript/connectors/
  fake-source/        Node HTTP server: fake chat source + admin API + webhooks
  sdk/                @habitat-network/connector-sdk
    src/pear.ts         PearApi over XRPC (batching, idempotent helpers)
    src/state.ts        GroupState over a small Sql interface
    src/context.ts      Lane, GroupContext, handler and message types
    src/queue.ts        consumer runner: dispatch, retry, rate-limit delay
    src/group-object.ts ConnectorGroup Durable Object base class
    src/oauth.ts        connect + callback routes, session store in the DO
    src/webhook.ts      HMAC verification helper
  testkit/            @habitat-network/connector-testkit
    src/fake-pear.ts    in-memory PearApi with rule checks
    src/harness.ts      in-memory GroupContext + queue drain (optional shuffle)
  reference/          the reference connector Worker
    src/source.ts       client for the fake source
    src/handlers.ts     access + content handlers
    src/worker.ts       routes, queue consumers, cron, DO class
    wrangler.jsonc
e2e/
  compose.yaml        + connector, fake-source services
  connector.Dockerfile
  tests/connector-reference.spec.ts
```

### Task 1: Fake chat source

**Files:** Create `typescript/connectors/fake-source/{package.json,src/server.ts,src/store.ts,src/main.ts,test/server.test.ts}`; add to `pnpm-workspace.yaml`.

**Interfaces — Produces (HTTP):**

- Source API, bearer token per workspace:
  `GET /api/channels?cursor&limit` → `{channels: [{id, name, private}], nextCursor?}`;
  `GET /api/channels/:id` → channel or 404;
  `GET /api/channels/:id/members?cursor` → `{members: [userId], nextCursor?}`;
  `GET /api/channels/:id/messages?cursor&limit` → `{messages: [{id, channelId, authorId, text, ts, editedTs?}], nextCursor?}`;
  `GET /api/messages/:id` → message or 404;
  `GET /api/users?cursor` → `{users: [{id, email, name}], nextCursor?}`.
- Admin API (tests): `POST /admin/workspaces` → `{workspaceId, token}`;
  `POST|PATCH|DELETE /admin/:ws/{users,channels,messages}[/:id]`;
  `PUT /admin/:ws/channels/:id/members` `{members}`;
  `PUT /admin/:ws/webhook` `{url, secret}`;
  `POST /admin/:ws/faults` `{status: 429|500, count, retryAfter?}`.
- Webhooks: every admin change POSTs `{type, channelId, messageId?, userId?}`
  to the workspace's URL with header `X-Fake-Signature: sha256=<hex HMAC of body>`.
  Types: `message.created|updated|deleted`, `channel.created|deleted|members_changed|privacy_changed`, `user.created`.

- [ ] Tests (vitest, real HTTP on an ephemeral port): paging returns every
      item exactly once with `limit=2`; a fault returns 429 with `Retry-After`
      then recovers; a change posts a correctly signed webhook.
- [ ] Implement with `node:http`, no dependencies. `main.ts` listens on
      `PORT` (default 4000).
- [ ] Commit.

### Task 2: SDK PearApi

**Files:** `sdk/src/pear.ts`, `sdk/test/pear.test.ts`.

**Interfaces — Produces:**

```ts
type Did = `did:${string}`;
type SpaceUri = string;
interface RecordPut {
  collection: string;
  rkey: string;
  value: Record<string, unknown>;
}
interface PearApi {
  createClosedSpace(spaceType: string, skey: string): Promise<SpaceUri>; // memberspace, members []; SpaceAlreadyExists → same uri
  deleteSpace(space: SpaceUri): Promise<void>; // SpaceNotFound → ok
  putRecords(space: SpaceUri, records: RecordPut[]): Promise<void>; // applyWrites, batches of PUT_BATCH
  deleteRecords(
    space: SpaceUri,
    keys: { collection: string; rkey: string }[],
  ): Promise<void>;
  listMembers(space: SpaceUri): Promise<Did[]>;
  setMembers(space: SpaceUri, readers: Did[]): Promise<void>; // diff, putMembers/removeMembers in batches of 100
  listRecords(
    space: SpaceUri,
    collection: string,
  ): Promise<{ rkey: string; value: unknown }[]>;
}
function createPearApi(
  fetchHandler: (path: string, init: RequestInit) => Promise<Response>,
  group: Did,
): PearApi;
class PearError extends Error {
  status: number;
  error: string;
}
```

`PUT_BATCH` is pear's `applyWrites` limit (read it from
`internal/pearserver/space_apply_writes.go` and the lexicon); the space URI
format sent is `at:space/...` as pear returns it.

- [ ] Tests with a recording fetch: createClosedSpace sends
      `{policy: {$type: memberspace policy, members: []}}` and maps
      `SpaceAlreadyExists` to the constructed URI; setMembers computes add and
      remove sets and batches 250 adds into 100/100/50.
- [ ] Implement; commit.

### Task 3: SDK GroupState

**Files:** `sdk/src/state.ts`, `sdk/test/state.test.ts` (Node `node:sqlite`).

**Interfaces — Produces:**

```ts
interface Sql {
  exec<T = Record<string, unknown>>(query: string, ...params: unknown[]): T[];
}
class GroupState {
  constructor(sql: Sql, now?: () => number);
  getSetting<T>(key: string): T | undefined;
  setSetting(key: string, value: unknown): void;
  remember(scope: string, key: string): void; // known item, updated_at = now
  forget(scope: string, key: string): void;
  isKnown(scope: string, key: string): boolean;
  beginCrawl(scope: string): string; // crawl id; supersedes an older crawl of scope
  markSeen(crawlId: string, keys: string[]): void; // also remembers them
  finishCrawl(crawlId: string): string[]; // known, unseen, updated before start; forgets them; [] if superseded
  nextGeneration(key: string): number;
  claimGeneration(key: string, gen: number): boolean; // true once for the newest gen; false if a newer one was claimed
}
```

- [ ] Tests: Review Focus 1 and 2; a superseded crawl's `finishCrawl` returns
      `[]`; `markSeen` of 1,000 keys works in one call.
- [ ] Implement as the DO's SQLite schema (works unchanged on
      `ctx.storage.sql`); commit.

### Task 4: SDK context, messages and queue runner

**Files:** `sdk/src/context.ts`, `sdk/src/queue.ts`, `sdk/test/queue.test.ts`.

**Interfaces — Produces:**

```ts
type Lane = "access" | "content";
interface Envelope<B = unknown> {
  group: Did;
  lane: Lane;
  body: B;
}
type ContentPear = Omit<PearApi, "setMembers">;
type AccessPear = Omit<PearApi, "putRecords" | "deleteRecords">;
interface GroupContext<L extends Lane = Lane> {
  group: Did;
  lane: L;
  pear: L extends "access" ? AccessPear : ContentPear;
  state: AsyncGroupState; // GroupState methods, async (DO RPC)
  enqueue(lane: Lane, body: unknown): Promise<void>;
}
interface Connector<B = unknown> {
  handleContent(ctx: GroupContext<"content">, body: B): Promise<void>;
  handleAccess(ctx: GroupContext<"access">, body: B): Promise<void>;
}
class RateLimited extends Error {
  retryAfterSeconds: number;
}
function runBatch(
  batch: MessageBatch<Envelope>,
  contextFor: (e: Envelope) => GroupContext,
  connector: Connector,
): Promise<void>;
```

Retry: `RateLimited` → `retry({delaySeconds: retryAfterSeconds})`; other
errors → `retry({delaySeconds: min(2^attempts, 300)})`; success → `ack()`.
Dead-lettering is the queue's `max_retries` + `dead_letter_queue`.

- [ ] Tests with a fake `MessageBatch`: Review Focus 3; one failing message
      does not fail its batch-mates.
- [ ] Implement; commit.

### Task 5: Test kit

**Files:** `testkit/src/fake-pear.ts`, `testkit/src/harness.ts`, tests.

**Interfaces — Produces:**

```ts
class FakePear implements PearApi {
  // one group's spaces
  spaces: Map<
    SpaceUri,
    { type: string; readers: Set<Did>; records: Map<string, unknown> }
  >;
  violations: string[]; // rule breaches seen
  forLane(lane: Lane): PearApi; // records which lane made each call
}
class Harness {
  constructor(
    connector: Connector,
    opts?: { group?: Did; shuffle?: boolean; seed?: number },
  );
  pear: FakePear;
  state: GroupState;
  enqueue(lane: Lane, body: unknown): void;
  drain(maxMessages?: number): Promise<void>; // runs both lanes; shuffle interleaves them randomly
}
```

Rule checks recorded in `violations`: a space created with readers;
`setMembers` from the content lane; record writes from the access lane;
readers containing a DID not returned by the harness' identity table.

- [ ] Tests on a toy connector that breaks each rule once.
- [ ] Commit.

### Task 6: Reference connector handlers

**Files:** `reference/src/source.ts`, `reference/src/handlers.ts`,
`reference/test/handlers.test.ts` (runs the fake source in-process and the
test kit harness, shuffled with three seeds).

**Bodies (content lane):** `{t: "crawl.channels", crawl?, cursor?}`,
`{t: "crawl.messages", channel, crawl?, cursor?}`, `{t: "message", channel,
message}`, `{t: "channel", channel}`.
**Bodies (access lane):** `{t: "crawl.access", cursor?}`,
`{t: "channel.access", channel}`.

Behaviour:

- `crawl.channels` page: create closed space per channel, `markSeen`,
  enqueue `crawl.messages` and `channel.access` per channel, then the next
  page; on the last page `finishCrawl` and delete unseen channels' spaces.
- `crawl.messages` page: put records, `markSeen`; last page deletes unseen
  records (scope `messages:<channel>`).
- `message`: re-read; 404 → delete record and `forget`; else put and
  `remember`.
- `channel`: re-read; 404 → delete space and `forget`; else create closed
  space and enqueue `channel.access` and `crawl.messages`.
- `channel.access`: `gen = nextGeneration`; read channel, then members
  (private) or all users (public); map email → DID with the settings table
  `identities`; `claimGeneration` then `setMembers`.
- `crawl.access`: enqueue `channel.access` for every channel, paged.
- Settings: `source = {baseUrl, token, webhookSecret}`,
  `identities = {[email]: did}`.
  (As built. Task 10 replaces the token and secret in `source` with a
  credential-store connection.)

- [ ] Tests: full crawl mirrors the fake source exactly; Review Focus 5;
      edit/delete events; channel deletion removes the space; a 500 during
      access sync leaves readers unchanged; no harness violations.
- [ ] Commit.

### Task 7: Reference connector Worker

**Files:** `reference/src/worker.ts`, `reference/wrangler.jsonc`,
`sdk/src/group-object.ts`, `sdk/src/oauth.ts`, `sdk/src/webhook.ts`.

Routes: `GET /oauth/client-metadata.json`; `GET /connect?group&admin`;
`GET /oauth/callback`; `POST /webhook/:group`; admin (bearer
`CONNECTOR_ADMIN_TOKEN`): `PUT /admin/groups/:group/settings`,
`POST /admin/groups/:group/sync`, `GET /admin/groups/:group/records`
(reads back through the group session, for tests).
Queues `connector-access`, `connector-content` (+ DLQs); cron every 15 min
enqueues `crawl.channels` and `crawl.access` for every connected group (a
`groups` list kept in a singleton registry DO).
Scope requested: `atproto` plus one `space:` scope naming the channel type,
the message collection, all record actions and
`manage=create&manage=update&manage=delete`.

- [ ] Smoke test under `wrangler dev`: client metadata served; a webhook
      with a bad signature gets 401 (Review Focus 4); `/admin/.../sync` enqueues.
- [ ] Commit.

### Task 8: End to end against pear

**Done differently (findings 10):** no compose services. `typescript/connectors/e2e/testbed.sh`
runs pear on SQLite behind a TLS front; `run.mjs` runs the scenario below with
Playwright and passed 9/9. The compose version stays as written for CI.

#### Original task (compose test bed)

**Files:** `e2e/compose.yaml`, `e2e/Caddyfile`, `e2e/connector.Dockerfile`,
`e2e/tests/connector-reference.spec.ts`.

- [ ] Add `fake-source` (node image running Task 1's server) and
      `connector` (`wrangler dev --ip 0.0.0.0` with local queues and DOs), Caddy
      host `connector.habitat-e2e.dev`, DNS alias for it.
- [ ] Spec (serial): seed a workspace (olive's email mapped to her DID, two
      channels, one private without olive); olive connects the connector to the
      shared org through pear's consent page; set settings; sync; poll
      `/admin/.../records` until both channel spaces and their messages are in
      pear and the private channel's readers exclude olive; post, edit and
      delete messages in the source and see the records change; add olive to the
      private channel and see her become a reader.
- [ ] Run `pnpm exec playwright test tests/connector-reference.spec.ts`
      against the compose test bed; record results in the findings log.
- [ ] Commit.

### Task 9: Staged readers, source-shaped records, identity space

Not started. Implements the design's "Identities, staged readers and record
shape" (findings 34). The `GroupState` storage exists.

**Files:**

- Modify: `typescript/connectors/reference/src/handlers.ts`,
  `src/worker.ts`, `test/handlers.test.ts`
- Modify: `typescript/connectors/testkit/src/harness.ts` (allowed readers
  come from `state.identities()`)
- Modify: `typescript/connectors/e2e/run.mjs`

**Interfaces:**

- Consumes: `GroupState.setIdentities(map): string[]`, `identities()`,
  `stageReaders(space, ids | "all")`, `stagedReaders(space)`,
  `stagedSpaces(ids)`, `dropStaged(space)`.
- Produces: access bodies `{t: "identities.sync"}`, `{t: "channel.apply",
channel}`, `{t: "identities.access"}`; content body
  `{t: "identities.publish"}`; `IDENTITY_SPACE_TYPE =
"network.habitat.connector.reference.identities"`, `IDENTITY_COLLECTION =
"network.habitat.connector.reference.identity"` (rkey = source user id,
  value `{sourceId, did}`).

- [ ] Tests first: message records equal the source's message JSON plus
      `$type` (no `authorDid`); a user mapped after a sync becomes a reader of
      their private channels and of public ones with no source read of
      channels or members (assert on the fetch log); an unmapped user loses
      access; the identity space holds exactly the mapped accounts; a deleted
      channel's staged list is dropped.
- [ ] `channel.access`: stage the source's member ids (`"all"` for a public
      channel), then set readers to `stagedReaders`.
- [ ] `identities.sync` (access): read the source's user directory, join to
      the email → DID setting, `setIdentities`; for each space in
      `stagedSpaces(changed)` enqueue `channel.apply`; enqueue
      `identities.publish` and `identities.access`.
- [ ] `channel.apply` (access): set readers to `stagedReaders`, no source
      read; nothing if the channel is not known or nothing is staged.
- [ ] `identities.publish` (content): create the identity space, put one
      record per mapping, delete records for accounts no longer mapped.
- [ ] Saving identities, `user.created` and the periodic sync enqueue
      `identities.sync`; saving identities no longer starts a full crawl.
- [ ] Request the identity space's scope alongside the channel scope.
- [ ] e2e: map bob after the first sync and see him become a reader; read
      the identity space's records.
- [ ] Commit.

### Task 10: Source access through pear's credential store

Not started. Blocked on the credential store's phase 4 (external proxy,
token and verify methods). Implements the design's "Source credentials"
(findings 36): the connector manages no source session.

**Files:**

- Create: `typescript/connectors/sdk/src/credentials.ts`,
  `sdk/test/credentials.test.ts`
- Create (pear): `internal/credentials/providers/fakechat/provider.go`, a
  test-only provider for the fake source built from `helpers.APIKey`
  (bearer) and `helpers.HMACWebhook{Header: "X-Fake-Signature", Prefix:
"sha256="}`
- Modify: `sdk/src/group-object.ts` (drop `verifyWebhook` with a local
  secret), `reference/src/source.ts`, `src/handlers.ts`, `src/worker.ts`,
  `testkit/src/harness.ts`, `e2e/testbed.sh`, `e2e/run.mjs`

**Interfaces:**

- Produces, in the SDK:
  - `sourceFetch(connection: string, req: {method, path, query?, headers?,
body?}): Promise<Response>` calling
    `network.habitat.credential.proxy` with the group session. A 429 keeps
    its `Retry-After`, so `RateLimited.fromResponse` is unchanged.
  - `sourceToken(connection: string): Promise<{accessToken, expiresAt}>`
    calling `getAccessToken`, cached in memory until shortly before
    `expiresAt`; never written to storage.
  - `verifySourceWebhook(connection: string, raw: string, headers:
Headers): Promise<boolean>` calling `verifyWebhook`.
  - `GroupContext.source`, a `FetchFn` bound to the group's connection, so
    handlers do not see the connection ID.
- Consumes: setting `source = {connection, pageSize?}` (no `baseUrl`,
  `token` or `webhookSecret`).

- [ ] Tests first (SDK, against a stub pear): proxy requests carry the
      connection and never an `Authorization` header of the caller's; a 429 is
      surfaced as `RateLimited` with the source's delay; `needs_reauth` and a
      revoked grant surface as a typed error the queue retries with backoff;
      `sourceToken` is refetched after expiry and is not in Durable Object
      storage.
- [ ] `SourceClient` takes the context's `source` fetch in place of a base
      URL and token.
- [ ] Webhook route: `verifySourceWebhook` in place of the local HMAC
      check; 401 when pear answers invalid.
- [ ] Request `rpc:network.habitat.credential.proxy` and
      `rpc:network.habitat.credential.verifyWebhook` with the space scopes.
- [ ] Connect flow: after pear's OAuth callback, send the admin to pear's
      connect-and-grant page for provider `fakechat`; store the returned
      connection ID in `source`.
- [ ] Test kit: the harness's `source` fetch goes straight to the fake
      source, and a second mode runs it through the same serialisation
      boundary as the proxy (findings 31).
- [ ] Test bed: register `fakechat` and allow the fake source's loopback
      host for external consumers behind a dev-only flag.
- [ ] e2e: the ten steps pass with no token or secret in connector
      storage; revoke the grant in pear and see the next sync fail and readers
      stay as they were.
- [ ] Commit.

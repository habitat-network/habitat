# App Server Refactor Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Rewrite the server side of `typescript/apps/app` around one typed XRPC client whose caller names the destination, two Durable Objects that own all PDS traffic, and a best-effort group stream, so the code is small and legible.

**Architecture:** Every XRPC call is `Xrpc.asUser(did)` (the user's PDS), `Xrpc.asGroup(org)` (the group's PDS), or either with `.proxyTo(service)` (forwarded by that PDS, e.g. to the group host). Calls are made by a `UserHost` or `GroupHost` Durable Object, one per DID, so a session's token refresh happens in one place; `GroupHost` also runs the group's pear stream while members are active. D1 is an index for data that is awkward to fetch live, kept current by the stream; group-scoped calls are authorized from the indexed memberships, with one authoritative check against the group's host when a user enters a group.

**Tech Stack:** TypeScript, Effect 4.1.7, `@atproto/lex` (`xrpc()` + generated `api` schemas), `@atproto/oauth-client`, Cloudflare Workers + Durable Objects (RPC) + D1/drizzle, TanStack Start, `@habitat-network/jetstream`, vitest (`@cloudflare/vitest-pool-workers`).

**Spec:** None written. The design is the user's direction in the planning conversation, recorded in "Design" below. Where this plan says "decision", it is the planner's call, not something the user stated.

## Design

### What the user asked for

- Calls go to the user PDS, the group PDS, or the group proxied through the user's PDS, and the caller chooses which. Stay typed from the generated `api`. Use the atproto xrpc client as much as possible.
- Durable Objects are the single point that calls a PDS, so refreshes are never concurrent. A group Durable Object handles the group's XRPC requests and subscribes to the group's stream. "Group" and "organization" mean the same thing.
- The stream is best effort: woken when a user is interacting with the org, kept alive while they are active, caught up from pear's snapshot after a long gap. The app does not depend on it for requests.
- Index into D1 only what is complicated to fetch at request time (docs yes, blobs no).
- Canonical Effect. Do not over-index on the current implementation.
- Space-credential reads stay, as one narrow, explicitly named route (the user's choice of "option 2").
- Group-scoped calls are enforced from the indexed membership records, not a pear round trip per call. One check is made with the group's host when the user switches to a group.
- The wait-for-the-stream write machinery (`awaitRecord`, `putRecordIndexed`, `deleteRecordIndexed`) is kept.

### Decisions (planner's calls)

1. **One client, destination in the call.** `Xrpc.asUser(did)` / `Xrpc.asGroup(org)` return an `XrpcClient`; `.proxyTo(service)` returns a client that sends `Atproto-Proxy`. Nothing adds a proxy header implicitly (today `SessionHost` does for `network.habitat.*`). A `network.habitat.*` or `org.atgrp.*` method called on `asUser` without `proxyTo` is a defect (`Effect.die`), so the omission fails in tests rather than in production for members on an outside PDS.
2. **Typed only.** The engine is `@atproto/lex`'s `xrpc(agent, method, options)`. The untyped `Habitat.call` is deleted; its one user (`com.atproto.space.getDelegationToken`) has a generated schema. `uploadBlob` and `getBlob` are the two byte-level methods on the client.
3. **Two Durable Object classes, Workers RPC.** `UserHost` (replaces `SessionHost`) and `GroupHost` (replaces `SessionHost` for groups plus `OrgStream`). Both use a shared `PdsSession` for restore-and-fetch. The Worker talks to them with RPC methods, not a synthetic `fetch` to `https://session.invalid`. An unusable session is answered as an ordinary XRPC error response (`401 {"error":"SessionUnavailable"}`), so there is one error path.
4. **Membership: checked on entry, enforced from the index.** `enterOrg` runs when a user switches to a group (the `g.$org` layout's `getGroup`): it reads the member's membership record from the group's PDS, makes their `memberships` row match (upsert or delete), and starts the stream. `requireOrg`, the gate on every other group-scoped call, reads only the `memberships` row; when there is no row it falls back to the `enterOrg` check once before refusing, so a member who just joined is not locked out by a lagging index. Both call `GroupHost.touch()`, which returns at once and never waits for catch-up. Accepted consequence: a member removed while the stream is down keeps access until the stream catches up or they next enter the group.
5. **Indexed writes wait for the stream.** `putRecordIndexed` / `deleteRecordIndexed` make the write with the client the caller names, then wait on `GroupHost.awaitRecord` for the stream to index it. `indexed: false` means the write was made but not seen in time (the runner's 15-second write timeout, or no stream); it is never an error.
6. **What is indexed:** docs (state, markdown, info, comments, grants), files and apps (one space each, so listing is many calls), and memberships (to list "my groups" and to authorize group-scoped calls). Not indexed: blobs, a group's roster and roles, its profile.
7. **The credential route** is `SpaceCredentials.as(did)`, used in exactly three places: `listWriters`; a blob in a repo the space's authority does not host; and reads of a group the app holds no session for (membership bootstrap, names on the Organizations page, the admin check before connecting). The third case was found while planning and is not in the user's "option 2" wording.
8. **One read rule, no host resolution.** Reading repo R in a space of group G as member M: R is G → `asGroup(G)` (credential as M when G is not connected); R is M → `asUser(M)`; otherwise the index, or for blobs the credential route. `spaceReads.ts`'s per-read PDS resolution goes away.

### Target layout (`typescript/apps/app/src/server/`)

| Path | Responsibility |
| --- | --- |
| `xrpc/errors.ts` | `HabitatError`, `SessionExpired`, and the one function that classifies a failed call |
| `xrpc/transport.ts` | `PdsTransport` service: a `fetch` per user DID and per group DID (live: the Durable Objects) |
| `xrpc/client.ts` | `Xrpc` service and `XrpcClient` |
| `xrpc/routes.ts` | `groupService(org)`, `instanceService` (the two proxy targets) |
| `xrpc/records.ts` | `spaceRecords(client, repo)`: typed get/list/put/create/delete/clear/createSpace over a client |
| `xrpc/credential.ts` | `SpaceCredentials` service (the narrow route) |
| `hosts/pdsSession.ts` | restore a DID's OAuth session and fetch as it |
| `hosts/userHost.ts` | `UserHost` Durable Object |
| `hosts/groupHost.ts` | `GroupHost` Durable Object: session + stream |
| `hosts/groupStream.ts` | the stream's Effect program (snapshot catch-up, live, idle stop) |
| `index/indexer.ts`, `index/domain.ts` | the one `LexIndexer` and the `Domain` type (moved from `stream/`) |
| `index/writes.ts` | `putRecordIndexed`, `deleteRecordIndexed`, `awaitIndexed` (moved from `stream/index.ts`) |
| `group/reader.ts` | `groupRecords(org, did)`: the single connected-or-credential branch |
| `group/access.ts` | `GroupAccess` service: membership, roles, capabilities, the `require*` checks |
| `group/gate.ts` | `enterOrg`, `requireOrg`, `myOrgs`, `refreshMemberships` |
| `group/profile.ts`, `group/writes.ts`, `group/connection.ts` | profile and names; group and member writes; connect/disconnect |
| `effect/{layers,run,orgFn,errors,services}.ts` | runtime, as today, minus `Habitat` |
| `blobs.ts`, `oauth.ts`, `session.ts`, `fns/*`, `docs/*`, `files/*`, `apps/*`, `members/*` | stay, ported to the new client |

Deleted: `sessions.ts`, `sessionHost.ts`, `habitatClient.ts`, `spaceReads.ts`, `pear/spaceRepo.ts`, `stream/*`, `groupSnapshot.ts`, `groupAuthz.ts`, `groups.ts`, `groupWrites.ts`, `groupSpaces.ts`, `effect/member.ts`.

## Global Constraints

- Effect code follows `external/effect/LLMS.md` (per `typescript/AGENTS.md`). The submodule may be empty: run `git submodule update --init external/effect` first.
- Services are `Context.Service` classes with a static `layer`; functions are `Effect.fn("name")`; errors are tagged and appear in the error channel; `Effect.runPromise`/`runFork` appear only in Durable Object methods and `effect/run.ts`.
- No `as never`, no untyped XRPC by NSID string. Every method comes from `api`.
- No proxy header is added anywhere except `XrpcClient.proxyTo`.
- The stream is best effort: entering a group, reads, and writes must not fail because the stream is stopped, failing, or behind. A write then returns `indexed: false`.
- Each task leaves `pnpm --filter app test` green; commit after each task.
- Run commands from the repo root. One test file: `pnpm --filter app exec vitest run test/<name>.test.ts`. Types: `pnpm --filter app exec tsc --noEmit`.
- Do not change pear, lexicons, or `typescript/internal` except where a task says so.

## Review Focus

1. **Concurrent calls while a token is expiring.** Twenty simultaneous calls as one DID cause exactly one refresh. Test in Task 2.
2. **A proxied call answered 401.** The member's own session was fine; the result is a `HabitatError` with status 403, not a sign-out. Test in Task 1.
3. **Stream unreachable.** With `GroupHost.touch()` rejecting or pear's `subscribe` refusing, `enterOrg`, `requireOrg` and a page's server functions still succeed, and an indexed write returns `indexed: false`. Tests in Tasks 3 and 5.
4. **Membership changes.** A removed member is refused once the stream indexes the removal, and at the latest when they next enter the group (`enterOrg` deletes the stale row). A member who joined a moment ago, with no row yet, is admitted through the fallback check. Tests in Task 5.
5. **The group's session lapses.** A member's request fails with `OrgNotConnected` (redirect to `/organizations`), never by clearing the member's cookie; the stream stops without retry storms. Tests in Tasks 2 and 5.

---

### Task 1: The XRPC client

**Files:**
- Create: `src/server/xrpc/errors.ts`, `src/server/xrpc/transport.ts`, `src/server/xrpc/client.ts`, `src/server/xrpc/routes.ts`
- Modify: `src/server/effect/errors.ts` (re-export `HabitatError`, `SessionExpired` from `xrpc/errors.ts`; move `failure`/`toHabitatError` logic there as `classify`)
- Test: `test/xrpcClient.test.ts`, `test/fakeTransport.ts`

**Interfaces:**
- Produces:

```ts
// xrpc/transport.ts
export type PdsFetch = (path: string, init?: RequestInit) => Promise<Response>;
export type SessionStatus = { issuer?: string } | { unavailable: string };
export interface PdsHost { readonly fetch: PdsFetch; readonly status: () => Promise<SessionStatus> }
export class PdsTransport extends Context.Service<PdsTransport, {
  readonly user: (did: DidString) => PdsHost;
  readonly group: (org: DidString) => PdsHost;
}>()("app/PdsTransport") {}

// xrpc/routes.ts
export type ServiceRef = `${DidString}#${string}`;
export const groupService: (org: DidString) => ServiceRef;            // `${org}#atgrp`
export const instanceService: Effect.Effect<ServiceRef, never, AppEnv>; // did:web:<APP_HABITAT_URL host>#atgrp

// xrpc/client.ts
export type XrpcFailure = HabitatError | SessionExpired;
export interface XrpcClient {
  readonly did: DidString;
  readonly call: <const M extends Query | Procedure>(
    method: Main<M>, options?: XrpcOptions<M>,
  ) => Effect.Effect<XrpcResponse<M>["body"], XrpcFailure>;
  readonly uploadBlob: (bytes: Uint8Array, mimeType: string) =>
    Effect.Effect<{ blob: LexValue; cid: string }, XrpcFailure>;
  readonly getBlob: (space: SpaceRefString, repo: DidString, cid: string) =>
    Effect.Effect<Uint8Array, XrpcFailure>;
  readonly proxyTo: (service: ServiceRef) => XrpcClient;
  // whether the session behind this client is usable, with its authorization server
  readonly status: Effect.Effect<{ issuer?: string }, SessionExpired>;
}
export class Xrpc extends Context.Service<Xrpc, {
  readonly asUser: (did: DidString) => XrpcClient;
  readonly asGroup: (org: DidString) => XrpcClient;
}>()("app/Xrpc") { static readonly layer: Layer.Layer<Xrpc, never, PdsTransport> }

// test/fakeTransport.ts
export function fakeTransport(handler: (req: {
  as: "user" | "group"; did: string; path: string; init?: RequestInit;
}) => Response | Promise<Response>): Layer.Layer<PdsTransport>;
```

- [ ] **Step 1: Write the failing tests** in `test/xrpcClient.test.ts`, each running an Effect with `Xrpc.layer` over `fakeTransport`:

```ts
it("asUser sends to the user's transport with no proxy header", ...)
// handler sees { as: "user", did: USER }, path starts "/xrpc/com.atproto.space.listSpaces",
// new Headers(init.headers).has("atproto-proxy") === false; result is the decoded body
it("asGroup sends to the group's transport", ...)            // as === "group", did === ORG
it("proxyTo sets Atproto-Proxy and leaves the original client unproxied", ...)
// header === `${ORG}#atgrp` on the proxied client; absent on a later call with the original
it("a direct 401 is SessionExpired for the calling DID", ...) // error._tag, error.did === USER
it("a proxied 401 is HabitatError 403", ...)                  // Review Focus 2
it("a 401 SessionUnavailable body is SessionExpired even when proxied", ...)
it("an XRPC error keeps its status and error name", ...)      // 404 {error:"RecordNotFound"} → status 404, error "RecordNotFound"
it("a network.habitat method on asUser without proxyTo is a defect", ...)
// Exit is a failure whose cause is a die mentioning "proxyTo"
it("uploadBlob posts the bytes with the mime type; getBlob returns the bytes", ...)
it("status fails SessionExpired when the host reports unavailable", ...)
```

- [ ] **Step 2: Run** `pnpm --filter app exec vitest run test/xrpcClient.test.ts`. Expected: FAIL, modules not found.

- [ ] **Step 3: Implement.** `xrpc/errors.ts` holds the two error classes and `classify(did, nsid, cause | {status, body}, proxied)`, lifted from today's `failure` and `toHabitatError` in `effect/services.ts` with the `SessionUnavailable` rule added. `client.ts` builds an `@atproto/lex` `Agent` (`{ did, fetchHandler }`) from the transport's `PdsFetch`, calls lex `xrpc()` inside `Effect.tryPromise`, and wraps each call in a span `Xrpc.call` with attributes `did`, `nsid`, `as`, `proxy`. `proxyTo` returns a new client; clients are immutable.

- [ ] **Step 4: Run the test file.** Expected: PASS.

- [ ] **Step 5: Commit** `app: add the destination-explicit XRPC client`.

---

### Task 2: `UserHost`, `GroupHost` (session half), live transport

**Files:**
- Create: `src/server/hosts/pdsSession.ts`, `src/server/hosts/userHost.ts`, `src/server/hosts/groupHost.ts`
- Modify: `src/server/entry.ts` (export the new classes), `wrangler.jsonc`, `src/server/xrpc/transport.ts` (add `PdsTransport.layer`), `src/server/effect/services.ts` (rebuild `Habitat` as a temporary shim over `Xrpc`), `src/server/effect/layers.ts`, `src/server/docs/rooms/docRoom.ts` (binding name only if it touches `SESSIONS`)
- Delete: `src/server/sessions.ts`, `src/server/sessionHost.ts`, `src/server/habitatClient.ts`, `test/sessionHost.test.ts`, `test/habitatClient.test.ts`
- Test: `test/hosts.test.ts` (port `sessionHost.test.ts` and `sessionRefresh.test.ts`)

**Interfaces:**
- Consumes: `PdsTransport`, `PdsHost`, `PdsFetch`, `Xrpc` (Task 1). `SessionStatus` is defined in `xrpc/transport.ts` in Task 1 and re-exported here.
- Produces:

```ts
// hosts/pdsSession.ts
export interface HostRequest {
  readonly path: string;                       // "/xrpc/..." on the DID's PDS
  readonly method: string;
  readonly headers: Record<string, string>;
  readonly body?: Uint8Array;
}
export class PdsSession {
  constructor(env: Env, did: string, onForget: () => Promise<void>);
  send(req: HostRequest): Promise<Response>;   // 401 {"error":"SessionUnavailable","message"} when it can't restore
  fetch(input: string, init?: RequestInit): Promise<Response>; // absolute URLs too; for the stream
  status(): Promise<SessionStatus>;
}
// hosts/userHost.ts — one per user DID, named by the DID
export class UserHost extends DurableObject<Env> { send(req: HostRequest): Promise<Response>; status(): Promise<SessionStatus> }
// hosts/groupHost.ts — one per group DID, named by the DID
export class GroupHost extends DurableObject<Env> { send(...); status(...) }  // Task 3 adds the stream
// xrpc/transport.ts
PdsTransport.layer: Layer.Layer<PdsTransport, never, AppEnv>  // user → env.USER_HOST, group → env.GROUP_HOST
```

- wrangler: bindings `USER_HOST` → `UserHost`, `GROUP_HOST` → `GroupHost`; remove `SESSIONS` and `ORG_STREAM`. Migration `v4`: `new_sqlite_classes: ["UserHost"]`, `renamed_classes: [{ from: "OrgStream", to: "GroupHost" }]`, `deleted_classes: ["SessionHost"]`. `GroupHost` keeps `OrgStream`'s object names (the org DID), so saved cursors survive. Sessions live in D1, so `SessionHost` has no state to move.
- `PdsSession` carries over today's `restore`/`forget` behavior from `sessionHost.ts` (a failed restore rebuilds the OAuth client and forgets the session). `GroupHost`'s `onForget` also deletes the `connected_orgs` row; `UserHost`'s does not.
- `Habitat` shim: `xrpc(did, m, o, call)` picks `asGroup(did)` when `did` has a `connected_orgs` row, else `asUser(did)`, and applies `call.proxy`; for `network.habitat.*` with no proxy it applies `instanceService` (preserving old implicit behavior until Task 9 deletes the shim). Mark it `@deprecated`.

- [ ] **Step 1: Write failing tests** in `test/hosts.test.ts` (reuse `test/fakeOAuth.ts`):

```ts
it("UserHost.send makes the call with the restored session", ...)
it("twenty concurrent sends during an expiring token refresh once", ...)   // Review Focus 1: fake token endpoint hit count === 1
it("a session that cannot be restored answers 401 SessionUnavailable and is forgotten", ...)
it("GroupHost forgetting its session deletes the connected_orgs row; UserHost does not touch it", ...) // Review Focus 5
it("no Atproto-Proxy header is added by a host", ...)   // send a network.habitat.* path; upstream sees none
```

- [ ] **Step 2: Run the file.** Expected: FAIL.
- [ ] **Step 3: Implement** the three files, the live `PdsTransport.layer`, wrangler changes, and the shim. Run `pnpm --filter app cf-typegen`.
- [ ] **Step 4: Run** `pnpm --filter app test`. Expected: PASS (old stream tests still pass against `OrgStream`'s code, which now reaches the group's session through `PdsTransport`; adjust its `fetch` wiring only).
- [ ] **Step 5: Commit** `app: UserHost and GroupHost own every PDS call`.

---

### Task 3: The group stream inside `GroupHost`

**Files:**
- Create: `src/server/hosts/groupStream.ts`, `src/server/index/indexer.ts`, `src/server/index/domain.ts`, `src/server/index/writes.ts` (moved from `stream/appIndexer.ts`, `stream/domain.ts`, `stream/index.ts`)
- Modify: `src/server/hosts/groupHost.ts`, `src/server/effect/layers.ts`, `src/server/effect/member.ts` (`OrgStreams.follow` → `GroupHosts.touch`; `requireOrg` treats the stream as not live until Task 5 replaces it), `src/server/files/files.server.ts`, `src/server/apps/apps.server.ts` (new `putRecordIndexed` / `deleteRecordIndexed` signatures)
- Delete: `src/server/stream/` (all four files)
- Test: `test/groupStream.test.ts` (port `orgStream.test.ts`, `stream.test.ts`)

**Interfaces:**
- Produces:

```ts
// hosts/groupHost.ts
export class GroupHost extends DurableObject<Env> {
  touch(): Promise<void>;          // marks activity; starts the stream if stopped and the group is connected; never waits for catch-up
  awaitRecord(uri: string, cid: string | null): Promise<boolean>;  // touches, then waits for the runner to index uri at cid (null: deleted); false when not seen in time or no stream
  cursor(): Promise<number | undefined>;   // diagnostics, tests
  isRunning(): Promise<boolean>;
  stopStream(): Promise<void>;
}
// hosts/groupStream.ts
export const IDLE_MS = 5 * 60_000;
export const groupStream: (opts: {
  readonly service: string;                 // APP_HABITAT_URL
  readonly fetch: PdsSession["fetch"];      // the host's own session; no hop to another object
  readonly indexer: LexIndexer;
  readonly cursor: { get: () => Promise<number | undefined>; set: (seq: number) => Promise<void> };
  readonly lastUsed: () => number;
}) => Effect.Effect<void, unknown, Scope.Scope>;   // replay({snapshot:true}) then live, raced against idle
// effect: the request side
export class GroupHosts extends Context.Service<GroupHosts, {
  readonly touch: (org: DidString) => Effect.Effect<void>;   // failures logged and swallowed
  readonly awaitRecord: (org: DidString, uri: string, cid: string | null) => Effect.Effect<boolean>;  // a failure is logged and answers false
}>()("app/GroupHosts") { static readonly layer: Layer.Layer<GroupHosts, never, AppEnv> }

// index/writes.ts — the writer is whichever client the caller names
export interface RecordTarget { space: SpaceRefString; repo: DidString; collection: NsidString; rkey: string }
export const awaitIndexed: (org: DidString, uri: string, cid: string | null) => Effect.Effect<boolean, never, GroupHosts>;
export const putRecordIndexed: (org: DidString, writer: XrpcClient, input: RecordTarget & { record: LexMap }) =>
  Effect.Effect<{ uri: string; cid: string; indexed: boolean }, XrpcFailure, GroupHosts>;
export const deleteRecordIndexed: (org: DidString, writer: XrpcClient, target: RecordTarget) =>
  Effect.Effect<{ indexed: boolean }, XrpcFailure, GroupHosts>;   // a record that isn't there: { indexed: true }, nothing to wait for
```

- The stream is one scoped fiber, as today: runner acquired with `Effect.acquireRelease`, raced against the idle timer, forgotten on exit so the next `touch()` rebuilds it with a fresh session. Batch `{ size: 50, window: "20 millis" }` and the `"cursor"` storage key are unchanged. There is no alarm and no retry loop: a stream that fails stays down until the next `touch()`.

- [ ] **Step 1: Write failing tests:**

```ts
it("touch starts the stream and returns before catch-up finishes", ...)   // snapshot handler blocked on a latch; touch() resolves; isRunning() === true
it("a second touch shares the running stream", ...)                        // one subscribe upgrade seen
it("catches up from the saved cursor via getSnapshot, then follows live", ...) // cursor() advances; rows in D1
it("stops after IDLE_MS without a touch and restarts on the next", ...)    // fake timers
it("touch on an unconnected group does nothing", ...)
it("touch resolves when subscribe is refused", ...)                        // Review Focus 3
it("awaitRecord answers true once the runner indexes the write, and for a delete with cid null", ...)
it("awaitRecord answers false when subscribe is refused or the group is unconnected", ...)  // Review Focus 3
it("putRecordIndexed writes with the given client and reports indexed", ...)   // fakeTransport sees the writer's { as, did }
it("deleteRecordIndexed of a missing record makes no wait and answers indexed: true", ...)
```

- [ ] **Step 2: Run.** Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `pnpm --filter app test`. Expected: PASS. `requireOrg` now always takes its "ask pear" path; Task 5 replaces it.
- [ ] **Step 5: Commit** `app: GroupHost runs the group's stream, best effort`.

---

### Task 4: Typed space records and the credential route

**Files:**
- Create: `src/server/xrpc/records.ts`, `src/server/xrpc/credential.ts`
- Test: `test/spaceRecords.test.ts`, `test/spaceCredentials.test.ts` (port the credential cases from `spaceReads.test.ts`)

**Interfaces:**
- Consumes: `XrpcClient`, `Xrpc`.
- Produces:

```ts
// xrpc/records.ts
export interface RecordAt { readonly space: SpaceRefString; readonly rkey: string }
export interface SpaceRecords {                      // reads and writes of `repo`, made by `client`
  readonly get: <R extends l.RecordSchema>(schema: R, at: RecordAt) =>
    Effect.Effect<l.Infer<R> | undefined, XrpcFailure>;            // RecordNotFound → undefined
  readonly list: <R extends l.RecordSchema>(schema: R, space: SpaceRefString) =>
    Effect.Effect<ReadonlyArray<{ rkey: string; cid: string; value: l.Infer<R> }>, XrpcFailure>; // all pages, limit 1000, stops on a repeated cursor
  readonly put: <R extends l.RecordSchema>(schema: R, at: RecordAt, value: Omit<l.InferInput<R>, "$type">) =>
    Effect.Effect<{ uri: string; cid: string }, XrpcFailure>;
  readonly create: <R extends l.RecordSchema>(schema: R, space: SpaceRefString, value: Omit<l.InferInput<R>, "$type">) =>
    Effect.Effect<{ uri: string; cid: string }, XrpcFailure>;
  readonly delete: (schema: { $type: NsidString }, at: RecordAt) => Effect.Effect<void, XrpcFailure>;  // RecordNotFound is success
  readonly clear: (space: SpaceRefString) => Effect.Effect<void, XrpcFailure>;                          // SpaceNotFound is success
  readonly putRaw: (collection: NsidString, at: RecordAt, record: LexMap) =>
    Effect.Effect<{ uri: string; cid: string }, XrpcFailure>;      // DocRoom's crdt record only
}
export const spaceRecords: (client: XrpcClient, repo?: DidString) => SpaceRecords;   // repo defaults to client.did
export const createSpace: (client: XrpcClient, spaceType: NsidString, policy: Policy, skey?: string) =>
  Effect.Effect<SpaceRefString, XrpcFailure>;
export const ifReadable: <A>(self: Effect.Effect<A, XrpcFailure>) => Effect.Effect<A | undefined, XrpcFailure>; // any 4xx HabitatError → undefined

// xrpc/credential.ts — the narrow route; see Design decision 7 for the only three permitted uses
export interface CredentialReads {
  readonly records: (repo: DidString) => Pick<SpaceRecords, "get" | "list">;
  readonly listWriters: (space: SpaceRefString) => Effect.Effect<ReadonlyArray<Writer>, XrpcFailure>;
  readonly getBlob: (space: SpaceRefString, repo: DidString, cid: string) => Effect.Effect<Uint8Array, XrpcFailure>;
}
export class SpaceCredentials extends Context.Service<SpaceCredentials, {
  readonly as: (reader: XrpcClient) => CredentialReads;    // the delegation token is minted with `reader`
}>()("app/SpaceCredentials") { static readonly layer: Layer.Layer<SpaceCredentials, never, Xrpc | OAuth> }
```

- `SpaceCredentials` wraps `internal/spaceSync`'s `SpaceClient` exactly as `spaceReads.ts` does today (`LayerMap` of readers keyed by `reader.did`, shared `Identity`, `requestRetries: 0`, `spaceReadFailure` mapping), with the delegation minted by `reader.call(com.atproto.space.getDelegationToken.main, { params: { space } })`. It contains no session-or-credential branching.

- [ ] **Step 1: Write failing tests:** `get` returns `undefined` on `RecordNotFound`; `list` follows cursors and stops on a repeat; `put`/`create` send `repo`, `collection`, `$type`; `delete`/`clear` treat the named errors as success; `ifReadable` maps 403 to `undefined` and rethrows 502 and `SessionExpired`; credential reads mint one delegation per (reader, space) for several reads; an expired reader session surfaces as `SessionExpired`, a refused credential as `HabitatError` 403.
- [ ] **Step 2: Run both files.** Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run both files.** Expected: PASS.
- [ ] **Step 5: Commit** `app: typed space records and the space-credential route`.

---

### Task 5: The group module and the gate

**Files:**
- Create: `src/server/group/reader.ts`, `src/server/group/access.ts`, `src/server/group/gate.ts`, `src/server/group/profile.ts`, `src/server/group/writes.ts`, `src/server/group/connection.ts`
- Modify: `src/server/effect/orgFn.ts` (import `requireOrg` from `group/gate`), `src/server/effect/layers.ts`, `src/db/memberships.ts` (add `deleteMembership(db, org, did)` if absent)
- Delete: `src/server/groupSnapshot.ts`, `src/server/groupAuthz.ts`, `src/server/groups.ts`, `src/server/groupWrites.ts`, `src/server/groupSpaces.ts`, `src/server/effect/member.ts` (move `CurrentSession`, `currentMember` to `effect/services.ts`)
- Test: `test/groupGate.test.ts` (port `requireOrg.test.ts`), port `groupAuthz`, `groupAdmin`, `groupCapabilities`, `groupNames`, `groupProfile`, `groupSnapshot`, `groupWrites`, `getProfiles` tests to the new modules with `fakeTransport`; delete `test/fakeSpaceReads.ts` when unused

**Interfaces:**
- Consumes: `Xrpc`, `spaceRecords`, `SpaceCredentials`, `GroupHosts`, `groupService`, `instanceService`.
- Produces:

```ts
// group/reader.ts — the one place that chooses how a group's own repo is read
export const groupRecords: (org: DidString, reader: DidString) =>
  Effect.Effect<Pick<SpaceRecords, "get" | "list">, never, Xrpc | SpaceCredentials | Database>;
// connected → spaceRecords(xrpc.asGroup(org)); else → credentials.as(xrpc.asUser(reader)).records(org)

// group/access.ts — cached for the request
export class GroupAccess extends Context.Service<GroupAccess, {
  readonly membership: (org: DidString, did: DidString) => Effect.Effect<atgrp.Membership | undefined, XrpcFailure>; // one getRecord, rkey = did
  readonly roles: (org: DidString, reader: DidString) => Effect.Effect<ReadonlyArray<atgrp.Role>, XrpcFailure>;
  readonly roster: (org: DidString, reader: DidString) => Effect.Effect<ReadonlyArray<atgrp.Membership>, XrpcFailure>;
  readonly access: (org: DidString, did: DidString) => Effect.Effect<atgrp.Access, XrpcFailure>;   // from membership + roles
}>()("app/GroupAccess") { static readonly layer }
export const requireCan: (did, org, capability: keyof GroupCapabilities) => Effect<atgrp.Access, Forbidden | XrpcFailure, GroupAccess>;
export const requireGroupAdmin: (did, org, message: string) => Effect<void, Forbidden | XrpcFailure, GroupAccess>;
export { requireAssignable, requireCanAssignEntries, groupCapabilities, isGroupAdmin, roleView };  // unchanged logic

// group/gate.ts
export interface OrgContext { readonly did: DidString; readonly org: DidString }
export const enterOrg: (org: string) => Effect<OrgContext, NotSignedIn | NotAMember | OrgNotConnected | XrpcFailure, ...>;   // authoritative; on switching to a group
export const requireOrg: (org: string) => Effect<OrgContext, NotSignedIn | NotAMember | OrgNotConnected | XrpcFailure, ...>; // from the index; every other call
export const myOrgs: Effect<DidString[], ...>;               // D1 memberships rows; bootstraps when there are none
export const refreshMemberships: Effect<DidString[], ...>;   // listSpaces at the user's PDS, each confirmed through groupRecords

// group/profile.ts
export const readGroupProfile, groupNames, listMembers, getProfiles;   // same results as today's groups.ts
// group/writes.ts
export const putGroupRecord, deleteGroupRecord, clearGroupRecords, writeInvite, createGroupSpace,
             ensureInbox, confirm, unconfirm, joinGroup, leaveGroup;   // joinAtgrp/leaveAtgrp renamed
// group/connection.ts
export const requireConnected, disconnectGroup;
```

- `enterOrg` in full: `currentMember`; validate `org` as a DID; `requireConnected(org)`; `GroupHosts.touch(org)`; `GroupAccess.membership(org, did)` (one `getRecord` as the group); present → upsert the member's `memberships` row with its roles; absent → delete the row and fail `NotAMember`. A `SessionExpired` whose `did` is `org` becomes `OrgNotConnected`.
- `requireOrg` in full: `currentMember`; validate `org`; `GroupHosts.touch(org)`; `isMemberOf(db, org, did)` → admit with no call to pear. No row → run `enterOrg(org)` and return its result. It does not check `connected_orgs` on the fast path: a function that calls as the group fails `OrgNotConnected` from the call itself.
- `orgFn.ts` gains `enterOrgFn(name, f)`, identical to `orgFn` but gated by `enterOrg`. Only `getGroup` in `fns/groups.ts` uses it: the `g.$org` layout loads it through `groupQuery(org)`, so it runs when the user switches to a group. Set that query's `staleTime` so it does not rerun on navigation within the group.
- Routing in this module: group's own records → `asGroup(org)`; a member's own records (`confirm`, `unconfirm`, `ensureInbox`) → `asUser(did)`; `org.atgrp.requestJoin` / `leaveGroup` and `getProfiles` with an org → `asUser(did).proxyTo(groupService(org))`; `getProfiles` without an org → `asUser(did).proxyTo(yield* instanceService)`.
- `myOrgs` no longer re-asks pear because a group is unconnected. Call `refreshMemberships` from the OAuth callback (`fns/auth.ts`) and the Organizations page's loader.

- [ ] **Step 1: Write failing tests** in `test/groupGate.test.ts`:

```ts
describe("enterOrg", () => {
  it("admits a member with one getRecord as the group and upserts their memberships row", ...)
  it("refuses a removed member and deletes their stale memberships row", ...)   // Review Focus 4
  it("succeeds when GroupHosts.touch fails", ...)                               // Review Focus 3
  it("an unconnected group fails OrgNotConnected", ...)
  it("the group's lapsed session fails OrgNotConnected, not SessionExpired for the member", ...) // Review Focus 5
});
describe("requireOrg", () => {
  it("admits a member from the memberships row with no call to pear", ...)      // fakeTransport sees zero requests
  it("falls back to the enterOrg check when there is no row, and admits a new member", ...) // Review Focus 4
  it("refuses a non-member with no row after the fallback check", ...)
  it("succeeds when GroupHosts.touch fails", ...)                               // Review Focus 3
  it("refuses a member whose row the stream's membership delete removed", ...)  // apply the members sink's del, then call
});
it("getGroup is gated by enterOrg; another group function by requireOrg", ...)
```
  and in the ported tests: `groupRecords` uses `asGroup` when connected and the credential as the reader when not; two `access` calls in one request make one membership read and one roles read.

- [ ] **Step 2: Run.** Expected: FAIL.
- [ ] **Step 3: Implement**, updating importers of the deleted files (`fns/*`, `groupAvatar.ts`, `docs/*`) to the new module paths. Calls those files still make through the `Habitat` shim stay for Tasks 6–8.
- [ ] **Step 4: Run** `pnpm --filter app test` and `pnpm --filter app exec tsc --noEmit`. Expected: PASS.
- [ ] **Step 5: Commit** `app: one group module; membership checked on entry, enforced from the index`.

---

### Task 6: Port groups, management, auth and MCP functions

**Files:**
- Modify: `src/server/fns/groups.ts`, `src/server/fns/manage.ts`, `src/server/fns/auth.ts`, `src/server/fns/mcp.ts`, `src/server/fns/profiles.ts`, `src/server/groupAvatar.ts`, `src/routes/api.group-avatar.ts`
- Test: existing tests for these; add `test/fnsRouting.test.ts`

**Interfaces:**
- Consumes: Tasks 1, 4, 5. Produces nothing new.

- Replace every `habitat.xrpc(did, m, o, viaGroup(org))` with `xrpc.asUser(did).proxyTo(groupService(org)).call(m, o)`, every `viaInstance` with `instanceService`, and every as-group call with `xrpc.asGroup(org)`. `fns/groups.ts`'s pending-invites listing uses `SpaceCredentials.as(xrpc.asGroup(org)).listWriters(space)` (permitted use 1).
- `fns/auth.ts` keeps using `OAuth` for authorize/callback/revoke. `Habitat.status(did)` (in `fns/mcp.ts` and `fns/groups.ts`) becomes `xrpc.asUser(did).status` or `xrpc.asGroup(org).status`.

- [ ] **Step 1: Write failing tests** in `test/fnsRouting.test.ts`, one per representative function, asserting `{ as, did, proxy }` seen by `fakeTransport`: MCP `addServer` → user + `groupService(org)`; create group → user + `instanceService`; update group about → group, no proxy; join → user + group proxy, then user with no proxy for the confirmation.
- [ ] **Step 2: Run.** Expected: FAIL.
- [ ] **Step 3: Port the files.**
- [ ] **Step 4: Run** `pnpm --filter app test`. Expected: PASS. `grep -rn "viaGroup\|viaInstance" typescript/apps/app/src` prints nothing.
- [ ] **Step 5: Commit** `app: group, management, auth and MCP calls name their destination`.

---

### Task 7: Port docs and `DocRoom`

**Files:**
- Modify: `src/server/fns/docs.ts`, `src/server/docs/docs.server.ts`, `src/server/docs/comments.server.ts`, `src/server/docs/sink.ts`, `src/server/docs/rooms/docRoom.ts`, `src/routes/ws.$docId.ts`
- Test: existing `doc*.test.ts`, `comments*.test.ts`, `setDocTitle.test.ts`

- `DocRoom.publish(did, ...)`: `const client = did === ownerDid ? xrpc.asGroup(did) : xrpc.asUser(did)`; then `client.uploadBlob` and `spaceRecords(client).putRaw` / `.put`. The room knows `ownerDid` (the group); make the choice at the one call site rather than inside a helper.
- `docsDomain` takes the blob reader as an Effect service requirement instead of the `SinkDeps.getBlob` promise callback; delete `SinkDeps`.
- Relationship grants (`network.habitat.relationship.*`) → `asUser(did).proxyTo(groupService(org))`.
- The functions' existing direct D1 writes after a pear write (`upsertDoc`, `upsertDocAccess`, ...) stay as they are.

- [ ] **Step 1: Add failing assertions** to `docRoomFlush.test.ts` (member edit → `as: "user"`, owner republish → `as: "group"`) and `docAccess.test.ts` (grant → user + group proxy).
- [ ] **Step 2: Run those files.** Expected: FAIL.
- [ ] **Step 3: Port.**
- [ ] **Step 4: Run** `pnpm --filter app test`. Expected: PASS.
- [ ] **Step 5: Commit** `app: docs and DocRoom on the new client`.

---

### Task 8: Port files, apps and blobs

**Files:**
- Modify: `src/server/fns/files.ts`, `src/server/fns/apps.ts`, `src/server/files/files.server.ts`, `src/server/files/sink.ts`, `src/server/apps/apps.server.ts`, `src/server/apps/sink.ts`, `src/server/apps/runner.ts`, `src/server/blobs.ts`, `src/routes/api.upload.ts`, `src/routes/api.download.ts`, `src/server/members/sink.ts`
- Test: existing `files.server`, `fileSink`, `apps.server`, `appSink`, `appRunner`, `blobs`, `membershipSink` tests

**Interfaces:**
- Produces:

```ts
// blobs.ts
export const readSpaceBlob: (space: SpaceRefString, repo: DidString, cid: string) =>
  Effect.Effect<Uint8Array, XrpcFailure, Xrpc | SpaceCredentials>;
```

- `readSpaceBlob`: `asGroup(authority).getBlob(...)`; on a 404 with `repo !== authority`, `SpaceCredentials.as(asGroup(authority)).getBlob(...)` (permitted use 2). Delete `getSpaceBlob`; `apps/runner.ts` runs the Effect on an `objectRuntime`.
- Indexed writes keep `putRecordIndexed` / `deleteRecordIndexed` (Task 3) and name their writer: `xrpc.asUser(did)` for a member's record, `xrpc.asGroup(org)` for the group's. Functions keep returning `indexed`.

- [ ] **Step 1: Write failing tests:** uploading a file writes with the member's client and returns `indexed: true` once the stream delivers it, and `indexed: false` (not an error) with no stream; deploying an app writes as the group; `readSpaceBlob` falls back to the credential only on 404 for a non-authority repo.
- [ ] **Step 2: Run.** Expected: FAIL.
- [ ] **Step 3: Port.**
- [ ] **Step 4: Run** `pnpm --filter app test`. Expected: PASS. `grep -rn "OrgStreams\|getSpaceBlob" typescript/apps/app/src` prints nothing.
- [ ] **Step 5: Commit** `app: files, apps and blobs on the new client`.

---

### Task 9: Delete the old client and settle the runtime

**Files:**
- Modify: `src/server/effect/services.ts` (delete `Habitat`, `makeHabitat`, `CallOptions`; keep `AppEnv`, `Database`, `OAuth`, `CurrentSession`, `currentMember`), `src/server/effect/layers.ts`, `src/server/effect/run.ts`
- Delete: `src/server/spaceReads.ts`, `src/server/pear/spaceRepo.ts`, `test/spaceReads.test.ts`, `test/requestServices.test.ts` cases that no longer apply
- Test: `test/requestServices.test.ts`

**Interfaces:**
- Produces:

```ts
// effect/layers.ts
export const IsolateLayer;   // AppEnv, Database, PdsTransport, Xrpc, GroupHosts — hold no per-request state
export const RequestLayer;   // OAuth, SpaceCredentials, GroupAccess — built fresh per run (Layer.fresh)
export const objectRuntime: (env: Env) => <A, E>(name: string, effect: Effect.Effect<A, E, ...>) => Promise<A>;
```

- Keep the existing comment explaining why `OAuth` must be request-scoped; it still holds for sign-in.

- [ ] **Step 1: Write failing tests:** two runs get different `GroupAccess` and `SpaceCredentials` instances and the same `Xrpc`; a run that makes no credential read builds no OAuth client.
- [ ] **Step 2: Run.** Expected: FAIL.
- [ ] **Step 3: Delete and rewire.** `grep -rn "Habitat\b\|SpaceReads\|spaceRepo\|sessionAgent" typescript/apps/app/src typescript/apps/app/test` prints nothing but the product name in comments and strings.
- [ ] **Step 4: Run** `pnpm --filter app test`, `pnpm --filter app exec tsc --noEmit`, `npx oxlint typescript/apps/app`. Expected: all PASS.
- [ ] **Step 5: Commit** `app: remove the Habitat service and SpaceReads`.

---

### Task 10: Document and verify end to end

**Files:**
- Modify: `typescript/apps/app/README.md` (add "How the server talks to atproto": the three destinations with one example each, the two hosts, the stream's lifecycle, what is indexed and why, the three permitted credential uses), `wrangler.jsonc` comments, `e2e/` only if it names a removed binding

- [ ] **Step 1: Write the README section** from the Design section above; keep it under 80 lines.
- [ ] **Step 2: Run the whole suite:** `pnpm --filter app test` and `pnpm --filter app build`. Expected: PASS.
- [ ] **Step 3: Run the e2e bed** with the tasks in `e2e/moon.yml`, and check by hand: sign in as a pear member and as an outside-PDS member; open a group; create and edit a doc in two browsers; upload and download a file; invite a member; remove a member and confirm they are refused once the stream indexes it; stop pear's stream endpoint and confirm pages still load and writes succeed with `indexed: false`.
- [ ] **Step 4: Measure:** `git ls-files typescript/apps/app/src/server | xargs wc -l | tail -1` against the starting 7,803 lines; record both numbers in the commit message.
- [ ] **Step 5: Commit** `app: document the server's atproto architecture`.

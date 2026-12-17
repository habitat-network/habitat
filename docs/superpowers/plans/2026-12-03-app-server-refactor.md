# App Server Refactor Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Rewrite the server side of `typescript/apps/app` around one typed XRPC client whose caller names the destination, two Durable Objects that own all PDS traffic, and a best-effort group stream, so the code is small and legible.

**Architecture:** Every XRPC call is `Xrpc.asUser(did)` (the user's PDS), `Xrpc.asGroup(org)` (the group's PDS), or either with `.proxyTo(service)` (forwarded by that PDS to the group host's `#atgrp` service). Calls are made by a `UserHost` or `GroupHost` Durable Object, one per DID, so a session's token refresh happens in one place; `GroupHost` also runs the group's pear stream while members are active. D1 is an index for data that is awkward to fetch live, kept current by the stream; group-scoped calls are authorized from the indexed memberships, with one authoritative check against the group's host when a user enters a group.

**Tech Stack:** TypeScript, Effect 4.1.7, `@atproto/lex` 0.8.0 (`Client`, `xrpcSafe`, generated `api` schemas), `@atproto/oauth-client`, Cloudflare Workers + Durable Objects (RPC) + D1/drizzle, TanStack Start, `@habitat-network/jetstream`, vitest 5 with `@effect/vitest` and `@cloudflare/vitest-plugin`.

**Spec:** None written. The design is the user's direction in the planning conversation, recorded in "Design" below. Where this plan says "decision", it is the planner's call, not something the user stated. The plan was checked against `external/effect`, `external/atproto`, `external/atproto-proposals` (0016), `external/atgrp-spec`, `external/group-host`, `external/jetstream-spaces` and pear's Go code; what that changed, and what it could not settle, is in "Checked against the references".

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

1. **One client, destination in the call.** `Xrpc.asUser(did)` / `Xrpc.asGroup(org)` return an `XrpcClient`; `.proxyTo(service)` returns a client whose calls carry that service. `XrpcClient` is a thin Effect facade over `@atproto/lex`'s `Client`: the destination is `Client`'s own `service` option, which lex turns into `Atproto-Proxy`, so the app writes no header code. Nothing adds a proxy implicitly (today `SessionHost` does for `network.habitat.*`). A `network.habitat.*` or `org.atgrp.*` method called on `asUser` without `proxyTo` is a defect (`Effect.die`), so the omission fails in tests rather than in production for members on an outside PDS.
   **The proxy target is the group host, never the group**, as in the reference group host (`external/group-host`): the app sends `Atproto-Proxy: <hostDid>#atgrp`, the host's own DID, and names the group in the request's params or body. There is one target, `groupHostService` (`did:web:<APP_HABITAT_URL host>#atgrp`). Today's `<groupDid>#atgrp` (`viaGroup`) goes away: the reference host publishes `#atgrp` only on its own DID document and refuses a token whose audience is anything else (`BadJwtAudience`).
2. **Typed only, non-throwing.** Calls go through `client.xrpcSafe(method, options)`, which returns a response or a typed failure instead of throwing; `classify` maps lex's failure classes to the app's errors. The untyped `Habitat.call` and the raw-fetch byte helpers are deleted: `com.atproto.space.getDelegationToken` and `com.atproto.space.getBlob` have generated schemas (a `*/*` output comes back as `Uint8Array`), and uploads use `Client.uploadBlob(bytes, { encoding })`, whose `com.atproto.repo.uploadBlob` schema ships with lex. `Client`'s `com.atproto.repo.*` record helpers are not used: space records need a `space` parameter, so `spaceRecords` (Task 4) is the app's own.
3. **Two Durable Object classes, Workers RPC.** `UserHost` (replaces `SessionHost`) and `GroupHost` (replaces `SessionHost` for groups plus `OrgStream`). Both use a shared `PdsSession` for restore-and-fetch. The Worker talks to them with RPC methods, not a synthetic `fetch` to `https://session.invalid`. An unusable session is answered as an ordinary XRPC error response (`401 {"error":"SessionUnavailable"}`), so there is one error path.
4. **Membership: checked on entry, enforced from the index.** `enterOrg` runs when a user switches to a group (the `g.$org` layout's `getGroup`): it reads the member's membership record from the group's PDS, makes their `memberships` row match (upsert or delete), and starts the stream. `requireOrg`, the gate on every other group-scoped call, reads only the `memberships` row; when there is no row it falls back to the `enterOrg` check once before refusing, so a member who just joined is not locked out by a lagging index. Both call `GroupHost.touch()`, which returns at once and never waits for catch-up. Accepted consequence: a member removed while the stream is down keeps access until the stream catches up or they next enter the group.
5. **Indexed writes wait for the stream.** `putRecordIndexed` / `deleteRecordIndexed` make the write with the client the caller names, then wait on `GroupHost.awaitRecord` for the stream to index it. `indexed: false` means the write was made but not seen in time (the runner's 15-second write timeout, or no stream); it is never an error.
6. **What is indexed:** docs (state, markdown, info, comments, grants), files and apps (one space each, so listing is many calls), and memberships (to list "my groups" and to authorize group-scoped calls). Not indexed: blobs, a group's roster and roles, its profile.
7. **The credential route** is `SpaceCredentials.as(reader)`, used in exactly four places: `listWriters` (it takes nothing else, on every host); reading the inviting groups' invite records in a member's own inbox, as the member; a blob in a repo the space's authority does not host; and reads of a group the app holds no session for (membership bootstrap, names on the Organizations page, the admin check before connecting). The second and fourth were found while planning and are not in the user's "option 2" wording.
8. **One read rule, no host resolution.** By who wrote the record:
   - **The group's own repo, in a space the group is the authority of** → `asGroup(G)` (the credential as the member when G is not connected). Not for spaces G writes into but does not own (a member's inbox): pear refuses G there.
   - **The member's own repo, in org.atgrp spaces** (their confirmation, their inbox) → `asUser(M)`. The member's scopes grant no read on docs, comments, files or apps spaces, so their own records there come from the index.
   - **Anyone else's repo** → the index; for blobs, the credential route.

   This drops something today's code does: reading a pear-hosted member's records live through the group's session. That works only because pear serves any pear-hosted repo to a session that can read the space; the proposal and the reference PDS serve an OAuth session its own repo only. Those reads now come from the index.

### Checked against the references

**Scope this makes explicit**

- **Proxying matches the reference group host.** How it handles a call a member's PDS proxies to it (`crates/group-host/src/group_api.rs`, `space_api.rs`, `api.rs`, `docs/reference/api.md` "Who asks"): the host's `did:web` document lists `#atgrp` (type `AtgrpGroupHost`) beside `#atproto_pds`; the caller is whoever signed the service-auth token (`iss`); `aud` must be the host's DID or `<hostDid>#<service>`; `lxm` must be the method; the group is a field of the request; a refusal is a 401 named `AuthMissing`, `BadJwt`, `BadJwtAudience`, `BadJwtIss` or `BadJwtLexiconMethod`, with no `WWW-Authenticate`. The app follows this from Task 1 on; pear's two halves are brought into line in Tasks 0A (as the PDS that forwards) and 11 (as the host that receives). What remains pear-only is the stream (`network.habitat.space.subscribe`): the reference host pushes changes instead.
- The app talks to one group host, the instance at `APP_HABITAT_URL`. A group on another host would need its host's DID resolved from the group (its `atproto_pds` endpoint); `groupHostService` is the single place to add that.
- Pear stays one process that is both the member's PDS and the group host, so it proxies to itself; the reference host refuses to ("a call is never proxied to this host itself"). That difference is kept on purpose.
- On a reference PDS, `Atproto-Proxy` affects only methods the PDS does not implement; `com.atproto.space.*` is always served locally. Pear forwards anything. The app proxies only `network.habitat.*` and `org.atgrp.*`, where both behave the same.

**Accepted, with the reference's wording**

- Enforcing group-scoped calls from the index (the user's decision). The atgrp spec says "The application is responsible for checking each member's permissions before using the group session on their behalf" (`spec.md:106`) and is silent on freshness. The host only ever checks the connecting admin. So while the stream is down, a removed member can still read group data the app fetches as the group, until the stream catches up or they next enter the group.
- Nothing on pear's stream reports lost read access, a writer's removal, account deactivation, or deletion of a space the group does not own. The index can keep showing such records. Pear keeps delete tombstones in its compacted log, so record deletes (membership deletes included) do arrive after any gap.

**Open: could not be settled from the code**

- **Proxied 401 and sign-out: fixed in Task 0A.** Pear's proxy copied the upstream's response headers, so an upstream `WWW-Authenticate: Bearer error="invalid_token"` reached the member's `OAuthSession`, which refreshes, retries, and on a second such answer deletes the member's session, below `classify`. The reference PDS and the reference group host pass back only a short list of headers; Task 0A makes pear do the same.
- Whether a member's scopes let them mint a delegation token for a group's members space at a non-pear PDS (the unconnected-group reads need it). Pear checks no scope there; today's code relies on that.
- Pear's access-token lifetime, which sets how often the stream reconnects.
- `@effect/platform-cloudflare` has an experimental cluster-entity mapping onto Durable Objects, the Effect-native form of "one actor per DID". Not used: it is experimental, needs Schema-serialized messages, and it is unclear whether it can hold the stream's long-lived socket.

### Target layout (`typescript/apps/app/src/server/`)

| Path                                                                                      | Responsibility                                                                                 |
| ----------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- |
| `xrpc/errors.ts`                                                                          | `HabitatError`, `SessionExpired`, and the one function that classifies a failed call           |
| `xrpc/transport.ts`                                                                       | `PdsTransport` service: a `fetch` per user DID and per group DID (live: the Durable Objects)   |
| `xrpc/client.ts`                                                                          | `Xrpc` service and `XrpcClient`                                                                |
| `xrpc/routes.ts`                                                                          | `groupHostService`, the one proxy target                                                       |
| `xrpc/records.ts`                                                                         | `spaceRecords(client, repo)`: typed get/list/put/create/delete/clear/createSpace over a client |
| `xrpc/credential.ts`                                                                      | `SpaceCredentials` service (the narrow route)                                                  |
| `hosts/pdsSession.ts`                                                                     | restore a DID's OAuth session and fetch as it                                                  |
| `hosts/userHost.ts`                                                                       | `UserHost` Durable Object                                                                      |
| `hosts/groupHost.ts`                                                                      | `GroupHost` Durable Object: session + stream                                                   |
| `hosts/groupStream.ts`                                                                    | the stream's Effect program (snapshot catch-up, live, idle stop)                               |
| `index/indexer.ts`, `index/domain.ts`                                                     | the one `LexIndexer` and the `Domain` type (moved from `stream/`)                              |
| `index/writes.ts`                                                                         | `putRecordIndexed`, `deleteRecordIndexed`, `awaitIndexed` (moved from `stream/index.ts`)       |
| `group/reader.ts`                                                                         | `groupRecords(org, did)`: the single connected-or-credential branch                            |
| `group/access.ts`                                                                         | `GroupAccess` service: membership, roles, capabilities, the `require*` checks                  |
| `group/gate.ts`                                                                           | `enterOrg`, `requireOrg`, `myOrgs`, `refreshMemberships`                                       |
| `group/profile.ts`, `group/writes.ts`, `group/connection.ts`                              | profile and names; group and member writes; connect/disconnect                                 |
| `effect/{layers,run,orgFn,errors,services}.ts`                                            | runtime, as today, minus `Habitat`                                                             |
| `blobs.ts`, `oauth.ts`, `session.ts`, `fns/*`, `docs/*`, `files/*`, `apps/*`, `members/*` | stay, ported to the new client                                                                 |

Deleted: `sessions.ts`, `sessionHost.ts`, `habitatClient.ts`, `spaceReads.ts`, `pear/spaceRepo.ts`, `stream/*`, `groupSnapshot.ts`, `groupAuthz.ts`, `groups.ts`, `groupWrites.ts`, `groupSpaces.ts`, `effect/member.ts`.

## Global Constraints

- Effect code follows `external/effect/LLMS.md` (per `typescript/AGENTS.md`). Run `git submodule update --init external/effect` first. The submodule is at 4.2.0 and the app pins 4.1.7; the 4.2.0 changelog renames or removes nothing this plan uses.
- Services are `Context.Service` classes with a static `layer`, built with `Layer.effect(X, Effect.gen(...))` returning `X.of({...})`; get one with `yield* X`.
- Functions that are worth a span are `Effect.fn("Module.name")`, named after the function; internal and hot-path helpers are `Effect.fnUntraced`. No `.pipe` on an `Effect.fn` (pass combinators as further arguments). No function that only wraps and returns `Effect.gen`.
- Errors are `Schema.TaggedError` (as `effect/errors.ts` already is), raised with `return yield* new Err(...)`, with a `cause: Schema.Defect()` field where they wrap another failure. No `unknown` error channels.
- Fallible I/O (D1, Durable Object stubs, lex) is `Effect.tryPromise` with a tagged error; `Effect.promise` only where a rejection really is a defect.
- Effects are run only through a `ManagedRuntime`: `runEffect`/`runHandler` in `effect/run.ts`, and `objectRuntime(env)` inside a Durable Object. No bare `Effect.runPromise` / `runSync` / `runFork`.
- Log with `Effect.log*`, not `console.*`. Durations are `Duration` inputs (`"5 minutes"`), time comes from `Clock`.
- XRPC payloads are validated by the lex schemas; anything else that crosses a boundary (an XRPC error body, a Durable Object RPC payload) is decoded with `Schema`, not hand-written predicates.
- One deliberate departure from LLMS.md, for legibility: `PdsTransport` exposes a Promise `fetch` because it is exactly lex's `Agent.fetchHandler` seam between two Promise APIs (a Durable Object stub and lex).
- Tests use `@effect/vitest` (Task 0B): `it.effect` for anything that runs an Effect, `layer(L)("name", (it) => ...)` for a layer shared by a block, `TestClock.adjust` (from `effect/testing`) for time, `assert` from `@effect/vitest`. A failure is asserted with `Effect.flip` or `Effect.exit`, never try/catch. Fakes are layers, in `test/fake*.ts`. No `Effect.runPromise*` in `test/` for tests this plan writes or ports; tests it does not touch stay as they are.
- No `as never`, no untyped XRPC by NSID string, no raw `fetch` to an `/xrpc/` path. Every method is a generated schema from `api` (or lex's own, for `uploadBlob`).
- No proxy is set anywhere except `XrpcClient.proxyTo`, and its only argument is `groupHostService`. A group's DID is never a proxy target.
- The stream is best effort: entering a group, reads, and writes must not fail because the stream is stopped, failing, or behind. A write then returns `indexed: false`.
- Each task leaves `pnpm --filter app test` green; commit after each task. The `it(...)` lines in the tasks below are test names and assertions; write each as `it.effect` unless it runs no Effect.
- Run commands from the repo root. One test file: `pnpm --filter app exec vitest run test/<name>.test.ts`. Types: `pnpm --filter app exec tsc --noEmit`.
- Do not change lexicons or other `typescript/` packages except where a task says so (Task 3 adds one callback to `typescript/jetstream`). Pear changes are only those in Tasks 0A and 11; Go code there follows the repo's `go-tdd` skill.

## Review Focus

1. **Concurrent calls while a token is expiring.** Twenty simultaneous calls as one DID, with the stored token about to expire, cause exactly one refresh. (The other path, twenty calls each answered `401 invalid_token`, is serialized by the library but refreshes once per call; that is correct, just not one.) Test in Task 2.
2. **A proxied call answered 401.** The result is a `HabitatError` with status 403, and the member stays signed in, including when the upstream's 401 carried `WWW-Authenticate: Bearer error="invalid_token"`. `classify` covers the first half (test in Task 1); pear's proxy no longer forwarding that header covers the second (test in Task 0A, and an app-side test in Task 2 that the session survives when no such header arrives).
3. **Stream unreachable.** With `GroupHost.touch()` rejecting or pear's `subscribe` refusing, `enterOrg`, `requireOrg` and a page's server functions still succeed, and an indexed write returns `indexed: false`. Tests in Tasks 3 and 5.
4. **Membership changes.** A removed member is refused once the stream indexes the removal, and at the latest when they next enter the group (`enterOrg` deletes the stale row). A member who joined a moment ago, with no row yet, is admitted through the fallback check. Tests in Task 5.
5. **The group's session lapses.** A member's request fails with `OrgNotConnected` (redirect to `/organizations`), never by clearing the member's cookie; the stream stops without retry storms. Tests in Tasks 2 and 5.

---

### Task 0A: Pear as the PDS that forwards a proxied call (Go)

Independent of the app tasks; land it first so the app's proxied calls behave as Tasks 1 and 2 assume. The model is the reference group host's own outbound proxy, `external/group-host/crates/group-host/src/proxy.rs`, which follows the reference PDS (`external/atproto/packages/pds/src/pipethrough.ts`).

**Files:**

- Modify: `internal/forwarding/service_proxy.go`
- Test: `internal/forwarding/service_proxy_test.go`

**Interfaces:**

- Produces, for a request carrying `Atproto-Proxy: <did>#<service>`:
  - **Header parse**: 400 `InvalidRequest` for no `#`, an empty DID, an empty service id, a second `#`, or a space.
  - **Protected methods**: every `com.atproto.admin.*` and the fifteen in `proxy.rs`'s `PROTECTED` are refused, 400 `InvalidToken` "Bad token method".
  - **The token pear signs**: `iss` the caller, `aud` the target's full `did#service` (unchanged from before), `lxm` the method, expiring in 60 seconds.
  - **Request headers sent on**: only `accept-encoding` (`identity` when absent), `accept-language`, `atproto-accept-labelers`, `x-bsky-topics`, every `x-atproto-*`, and for a POST its `content-type` and `content-encoding` (today: every header but a deny-list, so cookies and anything else the caller sent go upstream).
  - **Answer passed back**: a success is streamed with `atproto-repo-rev`, `atproto-content-labelers`, `retry-after` and its `content-*` headers, nothing else. A failure is rebuilt as `{"error","message"}` JSON: the upstream's `error`/`message` when its body is JSON, else the status's XRPC name (`proxy.rs` `NAMES`); status unchanged except 500 → 502; only the three named headers. So `WWW-Authenticate` never comes back.
  - **Unchanged**: pear still proxies to itself, and still proxies a method it implements.

- [ ] **Step 1: Write the failing tests**, modeled on `TestServiceProxyIntegration_ForwardsWithServiceAuth`:

```go
func TestServiceProxy_TokenAudienceIncludesService(t *testing.T)  // upstream decodes the JWT: aud == "did:web:host.test#<service>", lxm == nsid, exp-iat <= 60
func TestServiceProxy_SendsOnlyAllowedRequestHeaders(t *testing.T) // Cookie, X-Custom dropped; Accept-Language, X-Atproto-Foo, Content-Type (POST) kept
func TestServiceProxy_PassesBackOnlyAllowedHeaders(t *testing.T)   // success: Content-Type, Retry-After, Atproto-Repo-Rev kept; Set-Cookie, X-Custom dropped
func TestServiceProxy_UpstreamFailureIsRebuilt(t *testing.T)
// upstream 401 + `WWW-Authenticate: Bearer error="invalid_token"` + {"error":"BadJwtAudience","message":"m"}
//   → 401, body {"error":"BadJwtAudience","message":"m"}, no WWW-Authenticate
// upstream 401 with a non-JSON body → {"error":"AuthenticationRequired","message":"AuthenticationRequired"}
// upstream 500 → 502
func TestServiceProxy_ProtectedMethod_Returns400(t *testing.T)     // com.atproto.server.getSession, com.atproto.admin.anything
func TestServiceProxyMalformedHeader_Returns400(t *testing.T)      // existing; add the four other malformed shapes
```

- [ ] **Step 2: Run** `go test ./internal/forwarding/ -run 'TestServiceProxy' -v`. Expected: the new cases FAIL.
- [ ] **Step 3: Implement** in `service_proxy.go`: replace the header clone with the allow-list, the response copy loop with the two answer paths. Pear's own receiving side accepts `did#service` (`internal/authn/service_auth.go`, its `found` branch); the `TestServiceProxyIntegration_*` tests that proxy pear to itself must still pass.
- [ ] **Step 4: Run** `go test ./internal/forwarding/ ./internal/authn/ ./internal/pearserver/ -v`, `golangci-lint run ./internal/forwarding/`, and the Go integration suite under `integration/`. Expected: PASS.
- [ ] **Step 5: Commit** `pear: forward proxied calls the way the reference PDS does`.

**Pear behavior found in review and deliberately left alone**

- No `rpc:<lxm>?aud=<did>#<service>` scope check before proxying (the reference answers 403 `ScopeMissingError`). Pear enforces no account scopes anywhere yet; see the next item.
- A refused space read is answered `SpaceNotFound` (`internal/pearserver/fail.go`, `ErrDenied`). That hides whether a space exists; the app handles it (Tasks 4 and 5) instead of pear changing it.
- Pear does not enforce account `space:` scopes or check a scope in `getDelegationToken`, and its stream does not recheck the group session's authorizer. Enforcing these would refuse reads the app makes today as a member (`network.habitat.authMember` grants no read), so it needs the permission sets changed first: a separate piece of work. The app plan does not rely on any of the three.
- The group session reading any pear-hosted repo in a space it can read. The app stops using this (decision 8); pear need not change.

---

### Task 0B: Effect test harness

**Files:**

- Modify: `typescript/apps/app/package.json`, `typescript/apps/app/vitest.config.ts`, `pnpm-lock.yaml`, and whichever test files the codemod rewrites
- Create: `typescript/apps/app/test/effectHarness.test.ts`

**Why the dependency changes:** `@effect/vitest` 4.1.7 requires vitest 5; the app is on vitest 4 because `@cloudflare/vitest-pool-workers` (0.23.0, its last release, now deprecated) requires vitest ^4.1. Its successor `@cloudflare/vitest-plugin` 1.10.3 accepts vitest 5. A throwaway project with vitest 5.1.2, `@effect/vitest` 4.1.7, `effect` 4.1.7 and `@cloudflare/vitest-plugin` 1.10.3 ran `it.effect`, `TestClock`, `layer(...)` and a Durable Object RPC call inside workerd with no peer warnings. The app's own suite has not been run on that combination; Step 4 is where that is found out.

**Interfaces:**

- Produces: `devDependencies` of the app: `"vitest": "catalog:"` (the workspace catalog's `^5.0.3`), `"@effect/vitest": "^4.1.7"`, `"@cloudflare/vitest-plugin": "^1.10.3"`; `@cloudflare/vitest-pool-workers` removed. `typescript/apps/brain` also uses the old pool and is not touched.

- [ ] **Step 1: Write the failing test** `test/effectHarness.test.ts`:

```ts
import { assert, describe, it, layer } from "@effect/vitest";
import { TestClock } from "effect/testing";

it.effect("runs an Effect in workerd", ...)            // assert.strictEqual(yield* Effect.succeed(1), 1)
it.effect("TestClock drives sleeps", ...)              // fork Effect.sleep("5 minutes"), TestClock.adjust("5 minutes"), join
it.effect("reaches D1 through the Database layer", ...) // provide Database.layer + AppEnv; select from connected_orgs returns []
layer(Database.layer.pipe(Layer.provideMerge(AppEnv.layer)))("a shared layer", (it) => {
  it.effect("is built once for the block", ...)
});
```

- [ ] **Step 2: Run** `pnpm --filter app exec vitest run test/effectHarness.test.ts`. Expected: FAIL, `@effect/vitest` not found.
- [ ] **Step 3: Change the dependencies** as above, run `npx @cloudflare/codemods vitest:pool-workers-to-vitest-plugin` in `typescript/apps/app`, then `pnpm install`. Keep `vitest.config.ts`'s `tanstackStart()` plugin, aliases, `readD1Migrations` and `setupFiles` as they are apart from the import path.
- [ ] **Step 4: Run** `pnpm --filter app test`. Expected: every existing test and the new file PASS. If the new plugin breaks existing tests in a way that is not a mechanical import change, stop and report: the fallback is to stay on vitest 4.1 with the old pool and add `@effect/vitest` under a pnpm `peerDependencyRules.allowedVersions` entry, a combination that also passed the same throwaway test.
- [ ] **Step 5: Commit** `app: test with @effect/vitest on vitest 5`.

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
export type PdsFetch = (
  path: `/${string}`,
  init: RequestInit,
) => Promise<Response>; // lex's FetchHandler
export interface PdsHost {
  readonly fetch: PdsFetch;
  readonly status: Effect.Effect<{ issuer?: string }, SessionExpired>;
}
export class PdsTransport extends Context.Service<
  PdsTransport,
  {
    readonly user: (did: DidString) => PdsHost;
    readonly group: (org: DidString) => PdsHost;
  }
>()("app/PdsTransport") {}

// xrpc/routes.ts — Service is lex's `${DidString}#${string}`
export const groupHostService: Effect.Effect<Service, never, AppEnv>; // did:web:<APP_HABITAT_URL host>#atgrp, the host's own DID; never a group's

// xrpc/errors.ts
export type CallError = HabitatError | SessionExpired;
export const classify: (
  did: DidString,
  proxied: boolean,
  failure: XrpcFailure,
) => CallError; // XrpcFailure is lex's

// xrpc/client.ts
export interface XrpcClient {
  readonly did: DidString;
  readonly call: <const M extends Query | Procedure>(
    method: Main<M>,
    options?: XrpcOptions<M>,
  ) => Effect.Effect<XrpcResponseBody<M>, CallError>;
  readonly uploadBlob: (
    bytes: Uint8Array,
    mimeType: string,
  ) => Effect.Effect<BlobRef, CallError>; // always the session's own PDS, never proxied
  readonly proxyTo: (service: Service) => XrpcClient;
  readonly status: Effect.Effect<{ issuer?: string }, SessionExpired>;
}
export class Xrpc extends Context.Service<
  Xrpc,
  {
    readonly asUser: (did: DidString) => XrpcClient;
    readonly asGroup: (org: DidString) => XrpcClient;
  }
>()("app/Xrpc") {
  static readonly layer: Layer.Layer<Xrpc, never, PdsTransport>;
}

// test/fakeTransport.ts
export function fakeTransport(
  handler: (req: {
    as: "user" | "group";
    did: string;
    path: string;
    init: RequestInit;
  }) => Response | Promise<Response>,
): Layer.Layer<PdsTransport>;
```

- Blobs are read with `client.call(com.atproto.space.getBlob.main, { params: { space, repo, cid } })`; there is no `getBlob` method.
- `classify` rules, in order: `XrpcResponseError` whose `error` is `SessionUnavailable` → `SessionExpired`; `XrpcAuthenticationError` (any 401) → `SessionExpired` when not proxied, `HabitatError` 403 when proxied; other `XrpcResponseError` → `HabitatError` with its `status`, `error`, `message`; `XrpcInternalError` whose `cause` is a `LexValidationError` → `HabitatError` 400 `InvalidRequest` (lex wraps request-validation failures this way; today's bare `instanceof LexValidationError` branch likely never fires); anything else → `HabitatError` status 0.

- [ ] **Step 1: Write the failing tests** in `test/xrpcClient.test.ts`, as `it.effect` tests providing `Xrpc.layer` over `fakeTransport`:

```ts
it("asUser sends to the user's transport with no proxy header", ...)
// handler sees { as: "user", did: USER }, path starts "/xrpc/com.atproto.space.listSpaces",
// new Headers(init.headers).has("atproto-proxy") === false; result is the decoded body
it("asGroup sends to the group's transport", ...)            // as === "group", did === ORG
it("proxyTo sets Atproto-Proxy and leaves the original client unproxied", ...)
// header === `did:web:<host>#atgrp` on the proxied client; absent on a later call with the original
it("a direct 401 is SessionExpired for the calling DID", ...) // error._tag, error.did === USER
it("a proxied 401 is HabitatError 403", ...)                  // Review Focus 2
it("a 401 SessionUnavailable body is SessionExpired even when proxied", ...)
it("an XRPC error keeps its status and error name", ...)      // 404 {error:"RecordNotFound"} → status 404, error "RecordNotFound"
it("a network.habitat method on asUser without proxyTo is a defect", ...)
// Exit is a failure whose cause is a die mentioning "proxyTo"
it("uploadBlob posts the bytes with the mime type as content-type and is never proxied", ...)  // also on a proxyTo client
it("a */* query output comes back as a Uint8Array", ...)   // com.atproto.space.getBlob
it("a params validation failure is HabitatError 400 InvalidRequest and sends nothing", ...)
it("status fails SessionExpired when the host reports unavailable", ...)
```

- [ ] **Step 2: Run** `pnpm --filter app exec vitest run test/xrpcClient.test.ts`. Expected: FAIL, modules not found.

- [ ] **Step 3: Implement.** `client.ts` builds one lex `Client` per `XrpcClient`: `new Client({ did, fetchHandler: host.fetch }, { service })`. `call` is `Effect.promise(() => client.xrpcSafe(method, options))`, then `success` → body, otherwise `Effect.fail(classify(...))`, in a span `Xrpc.call` with attributes `did`, `nsid`, `as`, `proxy`. `proxyTo` builds a new `Client` from the same agent; clients are immutable. `uploadBlob` is `client.uploadBlob(bytes, { encoding: mimeType })` (lex forces `service: null` there).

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

- Consumes: `PdsTransport`, `PdsHost`, `PdsFetch`, `Xrpc` (Task 1).
- Produces:

```ts
// hosts/pdsSession.ts
export interface HostRequest {
  readonly path: string;                       // "/xrpc/..." on the DID's PDS
  readonly method: string;
  readonly headers: Record<string, string>;
  readonly body?: Uint8Array;
}
export type SessionStatus = { _tag: "Usable"; issuer?: string } | { _tag: "Unavailable"; reason: string };   // crosses RPC as plain data
export class PdsSession {
  constructor(env: Env, did: string, onForget: () => Promise<void>);
  send(req: HostRequest): Promise<Response>;   // 401 {"error":"SessionUnavailable","message"} when it can't restore
  fetch(input: string, init?: RequestInit): Promise<Response>; // absolute URLs too, for the stream only: the token and DPoP proof go to whatever host is named, so only APP_HABITAT_URL
  status(): Promise<SessionStatus>;
}
// hosts/userHost.ts — one per user DID, named by the DID
export class UserHost extends DurableObject<Env> { send(req: HostRequest): Promise<Response>; status(): Promise<SessionStatus> }
// hosts/groupHost.ts — one per group DID, named by the DID
export class GroupHost extends DurableObject<Env> { send(...); status(...) }  // Task 3 adds the stream
// xrpc/transport.ts
PdsTransport.layer: Layer.Layer<PdsTransport, never, AppEnv>  // user → env.USER_HOST, group → env.GROUP_HOST
```

- The old `SessionHost` and the new hosts must never both be live for one DID: this task removes `SessionHost` in the same deploy that adds them.
- wrangler: bindings `USER_HOST` → `UserHost`, `GROUP_HOST` → `GroupHost`; remove `SESSIONS` and `ORG_STREAM`. Migration `v4`: `new_sqlite_classes: ["UserHost"]`, `renamed_classes: [{ from: "OrgStream", to: "GroupHost" }]`, `deleted_classes: ["SessionHost"]`. `GroupHost` keeps `OrgStream`'s object names (the org DID), so saved cursors survive. Sessions live in D1, so `SessionHost` has no state to move.
- `PdsSession` carries over today's `restore`/`forget` behavior from `sessionHost.ts` (a failed restore rebuilds the OAuth client and forgets the session). `GroupHost`'s `onForget` also deletes the `connected_orgs` row; `UserHost`'s does not.
- `Habitat` shim: `xrpc(did, m, o, call)` picks `asGroup(did)` when `did` has a `connected_orgs` row, else `asUser(did)`, and applies `call.proxy`; for `network.habitat.*` with no proxy it applies `groupHostService` (preserving old implicit behavior until Task 9 deletes the shim). Mark it `@deprecated`.

- [ ] **Step 1: Write failing tests** in `test/hosts.test.ts` (reuse `test/fakeOAuth.ts`):

```ts
it("UserHost.send makes the call with the restored session", ...)
it("twenty concurrent sends with the stored token about to expire refresh once", ...)   // Review Focus 1: fake token endpoint hit count === 1
it("a proxied 401 with no WWW-Authenticate header leaves the session stored and makes no refresh", ...)  // Review Focus 2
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

- Modify (outside the app): `typescript/jetstream/src/Jetstream.ts`, `typescript/jetstream/src/Runner.ts` (surface `#info` frames through `onInfo`)
- Create: `src/server/hosts/groupStream.ts`, `src/server/index/indexer.ts`, `src/server/index/domain.ts`, `src/server/index/writes.ts` (moved from `stream/appIndexer.ts`, `stream/domain.ts`, `stream/index.ts`)
- Modify: `src/server/hosts/groupHost.ts`, `src/server/effect/layers.ts`, `src/server/effect/member.ts` (`OrgStreams.follow` → `GroupHosts.touch`; `requireOrg` treats the stream as not live until Task 5 replaces it), `src/server/files/files.server.ts`, `src/server/apps/apps.server.ts` (new `putRecordIndexed` / `deleteRecordIndexed` signatures)
- Delete: `src/server/stream/` (all four files)
- Test: `test/groupStream.test.ts` (port `orgStream.test.ts`, `stream.test.ts`)

**Interfaces:**

- Produces:

```ts
// hosts/groupHost.ts
export class GroupHost extends DurableObject<Env> {
  touch(): Promise<void>; // marks activity; starts the stream if stopped and the group is connected; never waits for catch-up
  awaitRecord(uri: string, cid: string | null): Promise<boolean>; // touches, then waits for the runner to index uri at cid (null: deleted); false when not seen in time or no stream
  cursor(): Promise<number | undefined>; // diagnostics, tests
  isRunning(): Promise<boolean>;
  stopStream(): Promise<void>;
}
// hosts/groupStream.ts
export const IDLE: Duration.Input = "5 minutes";
export const groupStream: (opts: {
  readonly service: string; // APP_HABITAT_URL
  readonly fetch: PdsSession["fetch"]; // the host's own session; no hop to another object
  readonly indexer: LexIndexer;
  readonly cursor: {
    get: () => Promise<number | undefined>;
    set: (seq: number) => Promise<void>;
  };
  readonly lastUsed: Ref.Ref<number>; // millis from Clock.currentTimeMillis, set by touch()
}) => Effect.Effect<void, StreamStopped, Scope.Scope>; // replay({snapshot:true}) then live, raced against idle; StreamStopped is a Schema.TaggedError with cause
// effect: the request side
export class GroupHosts extends Context.Service<
  GroupHosts,
  {
    readonly touch: (org: DidString) => Effect.Effect<void>; // failures logged and swallowed
    readonly awaitRecord: (
      org: DidString,
      uri: string,
      cid: string | null,
    ) => Effect.Effect<boolean>; // a failure is logged and answers false
  }
>()("app/GroupHosts") {
  static readonly layer: Layer.Layer<GroupHosts, never, AppEnv>;
}

// index/writes.ts — the writer is whichever client the caller names
export interface RecordTarget {
  space: SpaceRefString;
  repo: DidString;
  collection: NsidString;
  rkey: string;
}
export const awaitIndexed: (
  org: DidString,
  uri: string,
  cid: string | null,
) => Effect.Effect<boolean, never, GroupHosts>;
export const putRecordIndexed: (
  org: DidString,
  writer: XrpcClient,
  input: RecordTarget & { record: LexMap },
) => Effect.Effect<
  { uri: string; cid: string; indexed: boolean },
  CallError,
  GroupHosts
>;
export const deleteRecordIndexed: (
  org: DidString,
  writer: XrpcClient,
  target: RecordTarget,
) => Effect.Effect<{ indexed: boolean }, CallError, GroupHosts>; // a record that isn't there: { indexed: true }, nothing to wait for
```

- The stream is one scoped fiber, as today: runner acquired with `Effect.acquireRelease`, raced against the idle timer, forgotten on exit so the next `touch()` rebuilds it with a fresh session. Batch `{ size: 50, window: "20 millis" }` and the `"cursor"` storage key are unchanged. There is no alarm and no retry loop of the app's own: a stream that fails stays down until the next `touch()`. Reconnecting after pear closes the socket with `ExpiredToken` stays inside the jetstream client, as today; it is a normal reconnect, not a failure. The cursor is saved only after the batch's D1 writes succeed.
- **FutureCursor.** If pear answers a saved cursor with an `#info FutureCursor` frame (its log was reset), the stream would silently start at the live tip and miss deletes, including membership deletes. The host must clear the cursor and replay the snapshot from 0. The jetstream client only logs that frame today, so this task adds an `onInfo` callback to `typescript/jetstream`'s runner options (the one permitted change outside the app).

- [ ] **Step 1: Write failing tests:**

```ts
it("touch starts the stream and returns before catch-up finishes", ...)   // snapshot handler blocked on a latch; touch() resolves; isRunning() === true
it("a second touch shares the running stream", ...)                        // one subscribe upgrade seen
it("catches up from the saved cursor via getSnapshot, then follows live", ...) // cursor() advances; rows in D1
it("stops after IDLE without a touch and restarts on the next", ...)    // TestClock.adjust(IDLE)
it("touch on an unconnected group does nothing", ...)
it("a FutureCursor info frame clears the cursor and replays the snapshot from 0", ...)
it("an ExpiredToken close reconnects with a refreshed token and the last seq", ...)
it("touch resolves when subscribe is refused", ...)                        // Review Focus 3
it("awaitRecord answers true once the runner indexes the write, and for a delete with cid null", ...)
it("awaitRecord answers false when subscribe is refused or the group is unconnected", ...)  // Review Focus 3
it("putRecordIndexed writes with the given client and reports indexed", ...)   // fakeTransport sees the writer's { as, did }
it("deleteRecordIndexed of a missing record makes no wait and answers indexed: true", ...)
```

A Durable Object runs on its own runtime and clock, which a test's `TestClock` does not reach. So the lifecycle tests (idle stop, snapshot then live, FutureCursor, ExpiredToken) run the `groupStream` Effect directly under `it.effect` with a fake jetstream service; the tests that go through the `GroupHost` stub cover only `touch` and `awaitRecord` wiring and never wait on time.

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
export interface RecordAt {
  readonly space: SpaceRefString;
  readonly rkey: string;
}
export interface SpaceRecords {
  // reads and writes of `repo`, made by `client`
  readonly get: <R extends l.RecordSchema>(
    schema: R,
    at: RecordAt,
  ) => Effect.Effect<l.InferOutput<R> | undefined, CallError>; // RecordNotFound → undefined, and nothing else
  readonly list: <R extends l.RecordSchema>(
    schema: R,
    space: SpaceRefString,
  ) => Effect.Effect<
    ReadonlyArray<{ rkey: string; cid: string; value: l.InferOutput<R> }>,
    CallError
  >; // all pages, limit 1000, stops on a repeated cursor
  readonly put: <R extends l.RecordSchema>(
    schema: R,
    at: RecordAt,
    value: Omit<l.InferInput<R>, "$type">,
  ) => Effect.Effect<{ uri: string; cid: string }, CallError>;
  readonly create: <R extends l.RecordSchema>(
    schema: R,
    space: SpaceRefString,
    value: Omit<l.InferInput<R>, "$type">,
  ) => Effect.Effect<{ uri: string; cid: string }, CallError>;
  readonly delete: (
    schema: { $type: NsidString },
    at: RecordAt,
  ) => Effect.Effect<void, CallError>; // RecordNotFound is success
  readonly clear: (space: SpaceRefString) => Effect.Effect<void, CallError>; // SpaceNotFound is success
  readonly putRaw: (
    collection: NsidString,
    at: RecordAt,
    record: LexMap,
  ) => Effect.Effect<{ uri: string; cid: string }, CallError>; // DocRoom's crdt record only
}
export const spaceRecords: (
  client: XrpcClient,
  repo?: DidString,
) => SpaceRecords; // repo defaults to client.did
export const createSpace: (
  client: XrpcClient,
  spaceType: NsidString,
  policy: Policy,
  skey?: string,
) => Effect.Effect<SpaceRefString, CallError>;
export const ifReadable: <A>(
  self: Effect.Effect<A, CallError>,
) => Effect.Effect<A | undefined, CallError>; // any 4xx HabitatError → undefined. Display paths only: pear answers a refused read as SpaceNotFound (400), so this cannot tell "absent" from "refused"; never use it to decide membership or to delete index rows

// xrpc/credential.ts — the narrow route; see Design decision 7 for the only four permitted uses
export interface CredentialReads {
  readonly records: (repo: DidString) => Pick<SpaceRecords, "get" | "list">;
  readonly listWriters: (
    space: SpaceRefString,
  ) => Effect.Effect<ReadonlyArray<Writer>, CallError>;
  readonly getBlob: (
    space: SpaceRefString,
    repo: DidString,
    cid: string,
  ) => Effect.Effect<Uint8Array, CallError>;
}
export class SpaceCredentials extends Context.Service<
  SpaceCredentials,
  {
    readonly as: (reader: XrpcClient) => CredentialReads; // the delegation token is minted with `reader`
  }
>()("app/SpaceCredentials") {
  static readonly layer: Layer.Layer<SpaceCredentials, never, Xrpc | OAuth>;
}
```

- `SpaceCredentials` wraps `internal/spaceSync`'s `SpaceClient` exactly as `spaceReads.ts` does today (a `LayerMap.Service` of readers keyed by `reader.did`, shared `Identity`, `requestRetries: 0`, `spaceReadFailure` mapping), with the delegation minted by `reader.call(com.atproto.space.getDelegationToken.main, { params: { space } })`. It contains no session-or-credential branching.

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

- Consumes: `Xrpc`, `spaceRecords`, `SpaceCredentials`, `GroupHosts`, `groupHostService`.
- Produces:

```ts
// group/reader.ts — the one place that chooses how a group's own repo is read
export const groupRecords: (org: DidString, reader: DidString) =>
  Effect.Effect<Pick<SpaceRecords, "get" | "list">, never, Xrpc | SpaceCredentials | Database>;
// connected → spaceRecords(xrpc.asGroup(org)); else → credentials.as(xrpc.asUser(reader)).records(org)

// group/access.ts — cached for the request
export class GroupAccess extends Context.Service<GroupAccess, {
  readonly membership: (org: DidString, did: DidString) => Effect.Effect<atgrp.Membership | undefined, CallError>; // one getRecord, rkey = did
  readonly roles: (org: DidString, reader: DidString) => Effect.Effect<ReadonlyArray<atgrp.Role>, CallError>;
  readonly roster: (org: DidString, reader: DidString) => Effect.Effect<ReadonlyArray<atgrp.Membership>, CallError>;
  readonly access: (org: DidString, did: DidString) => Effect.Effect<atgrp.Access, CallError>;   // from the live membership record + roles, never the indexed row
}>()("app/GroupAccess") { static readonly layer }
export const requireCan: (did, org, capability: keyof GroupCapabilities) => Effect<atgrp.Access, Forbidden | CallError, GroupAccess>;
export const requireGroupAdmin: (did, org, message: string) => Effect<void, Forbidden | CallError, GroupAccess>;
export { requireAssignable, requireCanAssignEntries, groupCapabilities, isGroupAdmin, roleView };  // unchanged logic

// group/gate.ts
export interface OrgContext { readonly did: DidString; readonly org: DidString }
export const enterOrg: (org: string) => Effect<OrgContext, NotSignedIn | NotAMember | OrgNotConnected | CallError, ...>;   // authoritative; on switching to a group
export const requireOrg: (org: string) => Effect<OrgContext, NotSignedIn | NotAMember | OrgNotConnected | CallError, ...>; // from the index; every other call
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

- `enterOrg` in full: `currentMember`; validate `org` as a DID; `requireConnected(org)`; `GroupHosts.touch(org)`; `GroupAccess.membership(org, did)` (one `getRecord` as the group); present → upsert the member's `memberships` row with its roles; `RecordNotFound` → delete the row and fail `NotAMember`. Any other failure (pear down, `SpaceNotFound`, a 5xx) fails the call and leaves the row alone: pear reports a refused read as `SpaceNotFound`, so treating it as "not a member" would evict every member when the connecting admin loses their roles. A `SessionExpired` whose `did` is `org` becomes `OrgNotConnected`.
- `requireOrg` in full: `currentMember`; validate `org`; `GroupHosts.touch(org)`; `isMemberOf(db, org, did)` → admit with no call to pear. No row → run `enterOrg(org)` and return its result. It does not check `connected_orgs` on the fast path: a function that calls as the group fails `OrgNotConnected` from the call itself.
- `orgFn.ts` gains `enterOrgFn(name, f)`, identical to `orgFn` but gated by `enterOrg`. Only `getGroup` in `fns/groups.ts` uses it: the `g.$org` layout loads it through `groupQuery(org)`, so it runs when the user switches to a group. Set that query's `staleTime` so it does not rerun on navigation within the group.
- `memberships.roles` in D1 is display-only; capabilities always come from `GroupAccess.access`.
- Behavior this task does not change, though the spec differs: the roster lists every membership, where the spec's roster is confirmed members only (`spec.md:210`); and `refreshMemberships` finds groups through `listSpaces` at the user's PDS, which misses a member who has a membership but never wrote a confirmation.
- Routing in this module: group's own records in the group's own spaces → `asGroup(org)`; invites into a member's inbox are written with `asGroup(org)` but never read back with it; a member's own records (`confirm`, `unconfirm`, `ensureInbox`) → `asUser(did)`; `org.atgrp.requestJoin` / `leaveGroup` and `getProfiles` → `asUser(did).proxyTo(yield* groupHostService)`, with the group in the body (`group`) or params (`org`).
- `myOrgs` no longer re-asks pear because a group is unconnected. Call `refreshMemberships` from the OAuth callback (`fns/auth.ts`) and the Organizations page's loader.

- [ ] **Step 1: Write failing tests** in `test/groupGate.test.ts`:

```ts
describe("enterOrg", () => {
  it("admits a member with one getRecord as the group and upserts their memberships row", ...)
  it("refuses a removed member and deletes their stale memberships row", ...)   // Review Focus 4
  it("succeeds when GroupHosts.touch fails", ...)                               // Review Focus 3
  it("a SpaceNotFound or 5xx answer fails the call and keeps the memberships row", ...)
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

- Replace every `habitat.xrpc(did, m, o, viaGroup(org))` and every `viaInstance` call with `xrpc.asUser(did).proxyTo(yield* groupHostService).call(m, o)`, and every as-group call with `xrpc.asGroup(org)`. A call that used `viaGroup(org)` relied on the proxy header to say which group: check that its params or body name the group (`group`, `org`, or a space URI the group owns). If a method's lexicon has no such field, stop and report it rather than keep a group-DID target. `fns/groups.ts`'s `listInboxRecords` reads the member's own inbox: `const reads = SpaceCredentials.as(xrpc.asUser(did))`, then `reads.listWriters(inbox)` and, for each inviting group, `reads.records(group).list(invite schema, inbox)` (permitted uses 1 and 2). The group cannot read a member's inbox. `fns/manage.ts`'s `listInvitedInboxes` stays `listSpaces` as the group.
- `fns/auth.ts` keeps using `OAuth` for authorize/callback/revoke. `Habitat.status(did)` (in `fns/mcp.ts` and `fns/groups.ts`) becomes `xrpc.asUser(did).status` or `xrpc.asGroup(org).status`.

- [ ] **Step 1: Write failing tests** in `test/fnsRouting.test.ts`, one per representative function, asserting `{ as, did, proxy }` seen by `fakeTransport`: MCP `addServer` → user + `groupHostService`, and the request names the org; create group → user + `groupHostService`; update group about → group, no proxy; join → user + `groupHostService` with `group` in the body, then user with no proxy for the confirmation; listing the member's invites → every request is `as: "user"`, none as the group.
- [ ] **Step 2: Run.** Expected: FAIL.
- [ ] **Step 3: Port the files.**
- [ ] **Step 4: Run** `pnpm --filter app test`. Expected: PASS. `grep -rn "viaGroup\|viaInstance" typescript/apps/app/src` prints nothing.
- [ ] **Step 5: Commit** `app: group, management, auth and MCP calls name their destination`.

---

### Task 7: Port docs and `DocRoom`

**Files:**

- Modify: `src/server/fns/docs.ts`, `src/server/docs/docs.server.ts`, `src/server/docs/comments.server.ts`, `src/server/docs/sink.ts`, `src/server/docs/rooms/docRoom.ts`, `src/routes/ws.$docId.ts`
- Test: existing `doc*.test.ts`, `comments*.test.ts`, `setDocTitle.test.ts`

- `DocRoom.publish(did, ...)`: `const client = did === ownerDid ? xrpc.asGroup(did) : xrpc.asUser(did)`; then `client.uploadBlob` (which returns a `BlobRef`; there is no separate `cid`, use `getBlobCidString(blob)` where one is needed) and `spaceRecords(client).putRaw` / `.put`. The room knows `ownerDid` (the group); make the choice at the one call site rather than inside a helper.
- `docsDomain` takes the blob reader as an Effect service requirement instead of the `SinkDeps.getBlob` promise callback; delete `SinkDeps`.
- Relationship grants (`network.habitat.relationship.*`) → `asUser(did).proxyTo(yield* groupHostService)`; the space URI in the request names the group.
- The functions' existing direct D1 writes after a pear write (`upsertDoc`, `upsertDocAccess`, ...) stay as they are.

- [ ] **Step 1: Add failing assertions** to `docRoomFlush.test.ts` (member edit → `as: "user"`, owner republish → `as: "group"`) and `docAccess.test.ts` (grant → user + `groupHostService`).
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
export const readSpaceBlob: (
  space: SpaceRefString,
  repo: DidString,
  cid: string,
) => Effect.Effect<Uint8Array, CallError, Xrpc | SpaceCredentials>;
```

- `readSpaceBlob`: `asGroup(authority).call(com.atproto.space.getBlob.main, ...)`; on a 404 with `repo !== authority`, `SpaceCredentials.as(asGroup(authority)).getBlob(...)` (permitted use 3). Delete `getSpaceBlob`; `apps/runner.ts` runs the Effect on an `objectRuntime`.
- Indexed writes keep `putRecordIndexed` / `deleteRecordIndexed` (Task 3) and name their writer. File and app records live in the group's repo and are written with `xrpc.asGroup(org)`, as today (`files.server.ts` passes `orgDid`); the member's scopes cover neither. Functions keep returning `indexed`.

- [ ] **Step 1: Write failing tests:** uploading a file writes as the group and returns `indexed: true` once the stream delivers it, and `indexed: false` (not an error) with no stream; deploying an app writes as the group; `readSpaceBlob` falls back to the credential only on 404 for a non-authority repo.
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
- [ ] **Step 4: Run** `pnpm --filter app test`, `pnpm --filter app exec tsc --noEmit`, `npx oxlint typescript/apps/app`. Expected: all PASS. `grep -rn "Effect.runPromise" typescript/apps/app/test` lists only test files this plan never touched.
- [ ] **Step 5: Commit** `app: remove the Habitat service and SpaceReads`.

---

### Task 10: Document and verify end to end

**Files:**

- Modify: `typescript/apps/app/README.md` (add "How the server talks to atproto": the three destinations with one example each, the two hosts, the stream's lifecycle, what is indexed and why, the four permitted credential uses), `wrangler.jsonc` comments, `e2e/` only if it names a removed binding

- [ ] **Step 1: Write the README section** from the Design section above; keep it under 80 lines.
- [ ] **Step 2: Run the whole suite:** `pnpm --filter app test` and `pnpm --filter app build`. Expected: PASS.
- [ ] **Step 3: Run the e2e bed** with the tasks in `e2e/moon.yml`, and check by hand: sign in as a pear member and as an outside-PDS member; open a group; create and edit a doc in two browsers; upload and download a file; invite a member; remove a member and confirm they are refused once the stream indexes it; stop pear's stream endpoint and confirm pages still load and writes succeed with `indexed: false`.
- [ ] **Step 4: Measure:** `git ls-files typescript/apps/app/src/server | xargs wc -l | tail -1` against the starting 7,803 lines; record both numbers in the commit message.
- [ ] **Step 5: Commit** `app: document the server's atproto architecture`.

---

### Task 11: Pear as the group host that receives a proxied call (Go)

Run after Task 9, once no app code sends `<groupDid>#atgrp`. The model is `external/group-host`'s `for_host` and `caller` (`crates/group-host/src/group_api.rs`) and `service_caller` (`space_api.rs`).

**Files:**

- Modify: `internal/authn/service_auth.go`, `internal/pearserver/fail.go` (the refusal names), and their tests
- Test: `internal/authn/service_auth_test.go`

**Interfaces:**

- Produces, for service auth on pear's own `network.habitat.*` and `org.atgrp.*` methods:
  - `aud` is accepted only as the instance's DID or `<instanceDid>#<service>`. A token whose audience is a group's DID, with or without `#atgrp`, is refused. (Today a hosted group's DID is accepted.)
  - The caller is `iss`; the group comes from the request.
  - Refusals are 401 with these names and no `WWW-Authenticate`: `AuthMissing` (no token), `BadJwt` (malformed or bad signature), `BadJwtAudience`, `BadJwtIss` (signer unresolved or no key), `BadJwtLexiconMethod` (`lxm` is not the method). (Today: a generic `Unauthorized`.)
- Left as is: group DID documents keep their `#atgrp` entry. Nothing sends to it after this task. Removing it means auditing `internal/hive` and `typescript/internal/src/atprotoDirectory.ts`, which reads it, and is not needed to match the reference on the wire.

- [ ] **Step 1: Check the callers.** `grep -rn "#atgrp" --include=*.ts --include=*.tsx --include=*.go . | grep -v external/` shows no caller building `<groupDid>#atgrp` (when this plan was written the app was the only one). Check `typescript/apps/brain`, `typescript/habitat` and the MCP server for a proxied call that names a group as its target.
- [ ] **Step 2: Write the failing tests:**

```go
func TestServiceAuth_AcceptsInstanceDID(t *testing.T)            // aud "did:web:pear.test" and "did:web:pear.test#atgrp"
func TestServiceAuth_RefusesGroupAudience(t *testing.T)          // aud "<hosted group did>" and "<group did>#atgrp" → 401 BadJwtAudience
func TestServiceAuth_RefusalNames(t *testing.T)                  // table: missing → AuthMissing; garbage → BadJwt; wrong lxm → BadJwtLexiconMethod; unknown iss → BadJwtIss
func TestServiceAuth_RefusalHasNoWWWAuthenticate(t *testing.T)
```

- [ ] **Step 3: Run** `go test ./internal/authn/ -run TestServiceAuth -v`. Expected: FAIL.
- [ ] **Step 4: Implement.** Drop the hosted-group branch of the audience check (keep the instance's legacy DID while `legacyDID` is in use). Map each rejection to its name.
- [ ] **Step 5: Run** `go test ./internal/... -v`, the Go integration suite, and the app's e2e bed (Task 10, Step 3). Expected: PASS.
- [ ] **Step 6: Commit** `pear: accept service auth for the host alone, as the reference group host does`.

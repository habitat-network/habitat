# Gong Connector Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Mirror a company's Gong calls, transcripts and related data into its spaces, readable by the members who could open them in Gong.

**Architecture:** A new package, `typescript/connectors/gong`, hosted by the app like the other connectors. A cron queues one `tick` message. Under a lease, the tick runs whichever of ten resumable passes are due, one request a second, inside a daily request allowance. Content work reads Gong, writes records and stores who should read each space; access work only copies stored readers to pear.

**Tech Stack:** TypeScript, Cloudflare Workers (Durable Objects with SQLite, Queues, crons), vitest, the connector SDK and testkit, TanStack Start (app), Playwright and Docker compose (e2e).

**Spec:** `docs/superpowers/specs/2026-12-22-gong-connector-design.md`, on top of `docs/superpowers/specs/2026-12-15-external-connectors-design.md`.

## Global Constraints

- Branch `claude/external-connectors-design`; one commit per task; no force-push, no rebase of pushed commits.
- **When Gong's API does not say whether someone can see something, they do not see it.** An unknown access level counts as `none`; a call whose `isPrivate` is not exactly `false` is private.
- Record values are Gong's own objects through `toRecordValue`; ids are strings; no Habitat DIDs in records except in `gong.identity`. No `context` (CRM) and no `media` on calls.
- Spaces are created with no readers. Content work never sets readers; access work never writes records. A partial listing removes nothing. A failed pass keeps the last readers.
- At most 1 request a second and 3,000 a day, or 5,000 until the first sync ends; only a pass over users and profiles that has begun may go past that, to finish.
- Pear's proxy returns at most 5 MB and answers 502 `UpstreamFailure` above it. Do not raise the limit: a Worker has 128 MB.
- No change to pear (Go) beyond code generated from lexicons, nor to other connectors.
- TypeScript under `typescript/connectors/` is hand-formatted at about 100 columns; app files, lexicon JSON and docs use prettier.
- Do not run `pnpm install` (it drifts the lockfile): add the importer entry to `pnpm-lock.yaml` and the `node_modules` symlinks by hand, as Notion's are.
- Never skip a test. Tests inject the clock and the pacing sleep; none waits on real time.
- `external/airbyte` and Onyx `ee` are for ideas only; copy none of their code.

## Rulings

Decisions the design left open, or that Gong's API reference forced.

1. **One tick, not a queue of work.** Each step's progress is saved, so a crash repeats at most one step, and a call made private is never queued behind a first sync. A tick stops after 40 requests and the 5-minute cron starts the next: up to 11,500 a day, well over the allowance.
2. **Asking Gong for calls by id fails as a whole** if one id is gone or still being processed (404). `byIds` drops the ids the error names, and otherwise halves the list. Both cases read as "not available now": the call leaves Habitat and returns if Gong lists it again.
3. **Responses over 5 MB.** Transcripts are asked for 50 at a time and halved when too large. A listing that is too large restarts its window without content, then fetches content by id. So a first sync of 100,000 calls takes about a day and a half, not a day.
4. **Tracker timings are left out** (`trackerOccurrences`, `aiTrackerEvidence`). Asking for both cuts a page from 100 calls to 25. Which trackers came up, how often, and the summaries are kept.
5. **Coaching spaces are keyed by the manager and the people in the record**, not by the manager alone. Otherwise one person changing teams would close the manager's whole history. Gong's API only reports managers who themselves report to someone.
6. **Tasks are asked for linked, active users only.** It costs a request per user and workspace, and nobody else could read the result.
7. **A call that moves loses its scorecards at once**, and the scorecards pass runs next to write them back where they now belong.
8. **Coverage spaces are made when a call first needs one**, not for every user in every workspace.

## Review Focus

1. A 64-bit id sent as a JSON number (`callId` on a scorecard): kept digit for digit, so the scorecard finds its call.
2. One of 50 calls still being processed when transcripts are requested: the other 49 are written.
3. A crash between storing new readers and applying them: the next tick applies them.
4. A page cursor that expired overnight because the day's requests ran out: the window starts again and deletes nothing.
5. A user moved between permission profiles while profiles are being read, so seen in both or neither: they get no more than both profiles allow, or nothing, until the next hour.

## File Structure

```
typescript/connectors/gong/
  package.json, tsconfig.json       as Notion's (exports ".", "./worker", "./testing")
  src/access.ts                     who may see whose calls: pure
  src/source.ts                     GongClient over SourceFetch
  src/store.ts                      GongStore: the connector's own tables
  src/spaces.ts                     space types and keys, desired readers, placing records
  src/people.ts                     users and profiles pass; readers after a change
  src/calls.ts                      recent, month, all and backfill passes
  src/scorecards.ts, src/stats.ts   answered scorecards; statistics and coaching
  src/catalog.ts                    catalog and tasks
  src/schedule.ts                   passes, allowance, tick
  src/handlers.ts, src/index.ts     createGongConnector, exports
  src/worker.ts                     GongConnectorGroup (Durable Object)
  src/testing/{fake-gong,server,server-main}.ts
  test/*.test.ts                    one per source file, and server.test.ts
```

---

### Task 1: Space lexicons

**Files:**

- Create: `lexicons/network/habitat/connector/gong/{coverage,calls,scorecards,stats,coachings,tasks,catalog}.json`
- Modify: `lexicons/network/habitat/authGroup.json`, `lexicons/network/habitat/authMember.json`; generated Go, TypeScript and OpenAPI

**Interfaces:**

- Produces space types `network.habitat.connector.gong.<name>` (`type: "space"`, `key: "any"`, shaped like `notion/pages.json`) with these collections (each prefixed `network.habitat.connector.gong.`):

| space                                                                 | collections                                                                                         |
| --------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------- |
| `coverage`                                                            | none (`[]`)                                                                                         |
| `calls`                                                               | `call`, `transcript`                                                                                |
| `scorecards`                                                          | `answeredScorecard`                                                                                 |
| `stats`                                                               | `interactionStats`, `aggregateActivity`, `dailyActivity`                                            |
| `coachings` (the design's `gong.coaching`; that name is the record's) | `coaching`                                                                                          |
| `tasks`                                                               | `task`                                                                                              |
| `catalog`                                                             | `workspace`, `keywordTracker`, `aiTracker`, `scorecard`, `briefType`, `user`, `callOutcome`, `flow` |

- [ ] **Step 1:** Write the seven files. Each description says what the space holds, what its key is made of, and who reads it, taken from the design's "Spaces" section.
- [ ] **Step 2:** Add an entry per space, and one for `identities` (collection `identity`), beside Notion's: in `authGroup.json` with `action` and `manage` both `["create","update","delete"]`; in `authMember.json` with `action` `["read"]`.
- [ ] **Step 3:** Regenerate: `go run ./cmd/lexgen`; in `typescript/api`, `pnpm exec lex build --lexicons ../../lexicons --out ./src/generated --clear --index-file --defs-export`; in `typescript/xrpc-openapi-gen`, `npx tsx main.ts && cp spec/api.json ../../api-docs/static/api.json`. Run prettier on the JSON.
- [ ] **Step 4:** Run `go build ./... && go test ./lexicons/... ./internal/scope/...` and `npx tsc --noEmit -p typescript/api`. Expected: pass. If a space may not have empty `collections`, omit the property.
- [ ] **Step 5:** Commit `lexicons: Gong's space types`.

### Task 2: Who may see whose calls

**Files:**

- Create: `typescript/connectors/gong/{package.json,tsconfig.json}`, `src/access.ts`, `src/index.ts`
- Modify: `pnpm-lock.yaml` (importer entry)
- Test: `test/access.test.ts`

**Interfaces:**

- Produces:

```ts
export type Kind = "calls" | "coaching" | "insights";
export interface Access {
  level: string;
  teamLeadIds: string[];
}
export interface Person {
  id: string;
  email?: string;
  active: boolean;
  managerId?: string;
}
export interface Profile {
  id: string;
  workspace: string;
  userIds: string[];
  access: Record<Kind, Access>;
}
export interface People {
  persons: Person[];
  profiles: Profile[];
  workspaces: string[];
}
export class Rules {
  constructor(people: People);
  /** subject null: nobody in particular, so only level "all" covers it. */
  covers(
    viewer: string,
    subject: string | null,
    workspace: string,
    kind: Kind,
  ): boolean;
  /** Every active user who covers subject, sorted. */
  viewers(subject: string | null, workspace: string, kind: Kind): string[];
  /** Active, and some profile there gives any calls access but "none". */
  readsOwn(user: string, workspace: string): boolean;
  /** Every manager above the user, nearest first; a cycle ends the walk. */
  managersAbove(user: string): string[];
  workspacesOf(user: string): string[];
}
```

- [ ] **Step 1: Write the failing tests.** The company: `ceo` manages `vp`; `vp` manages `m1` and `m2`; `m1` manages `r1` and `r2`; `m2` manages `r3`. One helper builds `People` from a viewer's level.

```ts
it.each([
  // viewer, level, teamLeadIds, whose calls they see
  ["m1", "all", [], ["ceo", "vp", "m1", "m2", "r1", "r2", "r3"]],
  ["m1", "report-to-them", [], ["m1", "r1", "r2"]],
  ["vp", "report-to-them", [], ["vp", "m1", "m2", "r1", "r2", "r3"]],
  ["r1", "managers-team", [], ["r1", "r2"]],
  ["m1", "managers-team", [], ["m1", "m2", "r1", "r2", "r3"]],
  ["ceo", "managers-team", [], ["ceo"]],
  ["r1", "own", [], ["r1"]],
  ["r1", "account", [], ["r1"]],
  ["r1", "none", [], []],
  ["r1", "none", ["m2"], []],
  ["r1", "own", ["m2"], ["r1", "m2", "r3"]],
  ["r1", "something-new", ["m2"], []],
])("%s with %s and team leads %j sees %j", ...);
it("covers nobody in particular only with all", ...);
it("ends at a circular reporting line", ...);          // r1 → m1 → r1: both walks end
it("keeps workspaces apart", ...);                       // all in W1, no profile in W2 → false in W2
it("gives an inactive user nothing, but still covers their calls", ...);
it("gives a user in two profiles of a workspace only what both allow", ...); // all + own → own only
```

- [ ] **Step 2:** Run `npx vitest run test/access.test.ts`. Expected: FAIL, no module `../src/access.ts`.
- [ ] **Step 3:** Implement `Rules`. Precompute each subject's set of managers above, so `covers` is set lookups. `managers-team` covers the viewer and everyone with the viewer's manager above them. Team leads add themselves and everyone under them, for every known level but `none`.
- [ ] **Step 4:** Run the test and `npx tsc --noEmit`. Expected: pass.
- [ ] **Step 5:** Commit `gong: who may see whose calls`.

### Task 3: Gong's API, and a fake one

**Files:**

- Create: `src/source.ts`, `src/testing/{fake-gong,server,server-main}.ts`
- Test: `test/source.test.ts`, `test/server.test.ts`

**Interfaces:**

- Consumes: `SourceFetch`, `RateLimited`, `ConnectionUnavailable`, `PearError`; `Person`, `Profile`, `Access`.
- Produces:

```ts
export const GONG_PROVIDER = "gong.io";
export class CursorExpired extends Error {}
export class TooLarge extends Error {}
export class GongRefused extends Error {
  status: number;
} // 401, 403
export interface Page<T> {
  items: T[];
  cursor?: string;
}
export interface GongCall {
  metaData: {
    id: string;
    started: string;
    workspaceId?: string;
    primaryUserId?: string;
    isPrivate?: boolean;
  };
  parties?: { userId?: string; methods?: string[] }[];
}
export interface Range {
  from: string;
  to: string;
} // ISO date-times, or YYYY-MM-DD for statistics
/** before runs ahead of every request: it paces and counts (Task 7). */
export class GongClient {
  constructor(source: SourceFetch, before?: () => Promise<void>);
  users(cursor?: string): Promise<Page<GongUser>>;
  workspaces(): Promise<{ id: string; name?: string }[]>;
  profiles(workspace: string): Promise<GongProfile[]>;
  profileUsers(profile: string): Promise<string[]>;
  calls(
    range: Range,
    content: boolean,
    cursor?: string,
  ): Promise<Page<GongCall>>;
  callsById(ids: string[], content: boolean): Promise<GongCall[]>; // the available ones
  transcripts(
    ids: string[],
  ): Promise<{ callId: string; transcript: unknown[] }[]>;
  answeredScorecards(
    range: Range,
    cursor?: string,
  ): Promise<Page<AnsweredScorecard>>;
  stats(
    kind: "interaction" | "aggregate" | "daily",
    range: Range,
    cursor?: string,
  ): Promise<Page<Stats>>;
  coaching(
    workspace: string,
    seniorManager: string,
    range: Range,
  ): Promise<Coaching[]>;
  settings(
    kind: "trackers" | "scorecards" | "briefs" | "outcomes",
    workspace?: string,
  ): Promise<Record<string, unknown>[]>;
  flows(
    ownerEmail: string,
    workspace: string,
    cursor?: string,
  ): Promise<Page<Flow>>;
  flowSteps(ids: string[]): Promise<Flow[]>; // at most 20 ids
  tasks(user: string, workspace: string): Promise<Task[]>;
}
```

- `Stats` carries the response's `fromDateTime`, `toDateTime` and `timeZone`. `Coaching` is a `coachingData` item with the range, `timeZone` and `workspaceId` added.
- `FakeGong` holds users, profiles, workspaces, calls, scorecards, flows and tasks. It serves the endpoints above by path, and has `requests: {path, body}[]`, `failNext(path, status, body?)`, `processing(callId)`, `expireCursors()` and `source(): SourceFetch`. It pages at 100 (`pageSize` settable).
- `startFakeGong({port, host, client})` adds `/oauth2/authorize` (redirects at once with a code), `/oauth2/generate-customer-token` (Basic client auth; answers `api_base_url_for_customer`) and an admin API: `POST /admin/{users,profiles,calls,scorecards}` and `POST /admin/calls/private {id, on}`.

- [ ] **Step 1: Write the failing tests.**

```ts
it("keeps ids sent as 64-bit numbers digit for digit", ...);  // {"callId":7782342274025937895} → "7782342274025937895"
it("leaves long digits inside a string alone", ...);          // {"title":"call \"12345678901234567890\""}
it("asks for no CRM context, media or tracker timings", ...); // body: contentSelector.context "None"; none of the three
it("reads 404 on a listing as empty", ...);                   // calls, scorecards, all three stats
it("returns the other calls when one is still being processed", ...); // 404 naming one of 3 → 2 calls, 2 requests
it("halves a request by id whose 404 names no id", ...);
it("halves transcripts that are too large", ...);             // PearError 502 UpstreamFailure "too large"
it("gives up on one transcript that is too large alone, and returns the rest", ...);
it("throws TooLarge for a listing over the proxy's limit", ...);
it("throws CursorExpired for a 400 about the cursor", ...);
it("throws RateLimited with Retry-After on 429", ...);
it("throws GongRefused naming the scope on 401", ...);
it("reads 403 on tasks as none", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. Parse text through one replacer before `JSON.parse`: `/"(?:\\.|[^"\\])*"|-?\d{16,}(?![\d.eE])/g`, quoting only the matches that are not strings. Then turn a number under any key `id`, `ids`, `*Id` or `*Ids` into a string. Endpoints and parameters are in Gong's reference (`https://help.gong.io/apidocs/...`); `coaching` uses `workspace-id`, `manager-id`, `from` and `to`. `reviewMethod` is `BOTH`. Tasks send `types: ["FLOW","MANUAL"]`, `taskAction: ["CALL"]` and all three statuses. `callsById` sends at most 100 ids, `transcripts` 50.
- [ ] **Step 4:** Write `FakeGong` and the server as the tests need them. `server.test.ts` signs in through the server and reads a call.
- [ ] **Step 5:** Run both, and `tsc`. Expected: pass.
- [ ] **Step 6:** Commit `gong: API client and a fake Gong`.

### Task 4: The store, and placing records

**Files:**

- Create: `src/store.ts`, `src/spaces.ts`, `src/worker.ts`
- Test: `test/store.test.ts`, `test/spaces.test.ts`

**Interfaces:**

- Consumes: `Rules`, `People`; the SDK's `Sql`, `GroupState`, `durableSql`, `ConnectorGroup`.
- Produces (`spaces.ts`):

```ts
export type Spec =
  | { kind: "coverage"; workspace: string; user: string | null }
  | { kind: "calls"; workspace: string; private: boolean; people: string[] } // sorted
  | {
      kind: "scorecards";
      call: CallsSpec;
      readers: "call" | "managers" | "managersAndUser" | "user";
      user?: string;
    }
  | { kind: "stats"; user: string }
  | { kind: "coachings"; workspace: string; people: string[] }
  | { kind: "tasks"; user: string }
  | { kind: "catalog"; workspace: string | null };
export type CallsSpec = Extract<Spec, { kind: "calls" }>;
/** "<kind>/<skey>"; the skey of calls, scorecards and coachings is a hash of the spec, 128 bits of SHA-256 in hex. */
export function spaceKey(spec: Spec): Promise<string>;
/** Gong user ids, and coverage space keys to read through. */
export function desiredReaders(
  rules: Rules,
  spec: Spec,
): Promise<{ users: string[]; through: string[] }>;
/** The coverage spaces a non-private call, or a scorecard every reader of it sees, reads through. */
export function coverageOf(spec: Spec): Spec[];
export interface Placed {
  collection: string;
  id: string;
  rkey?: string;
  spec: Spec;
  value: unknown;
  parent?: string;
}
export function placeAll(
  ctx: GroupContext<"content">,
  store: AsyncGongStore,
  rules: Rules,
  items: Placed[],
): Promise<void>;
export function removeAll(
  ctx: GroupContext<"content">,
  store: AsyncGongStore,
  collection: string,
  ids: string[],
): Promise<void>;
```

- Produces (`store.ts`): `class GongStore { constructor(sql: Sql, state: GroupState, now?: () => number) }` and `AsyncGongStore`, its methods made async:

```ts
people(): People | undefined;  setPeople(p: People): void;
addSpaces(rows: { key: string; spec: Spec; users: string[]; through: string[] }[]): void;   // marks them to apply
setReaders(rows: { key: string; users: string[]; through: string[] }[]): void;              // only changed rows are marked
spaces(kind: Spec["kind"], after?: string, limit?: number): { key: string; spec: Spec }[];
knownSpaces(keys: string[]): string[];
readers(key: string): { version: number; users: Did[]; through: string[] } | undefined;
applied(key: string, version: number): void;   touch(keys: string[]): void;   toApply(limit: number): string[];
locations(collection: string, ids: string[]): { id: string; key: string; hash: string | null }[];
willWrite(rows: { collection: string; id: string; rkey: string; key: string; parent?: string }[]): void;
wrote(rows: { collection: string; id: string; key: string; hash: string }[]): void;
deleted(rows: { collection: string; id: string; key: string }[]): void;
childrenOf(collection: string, parents: string[]): string[];
idsIn(key: string, collection: string): string[];
emptySpaces(limit: number): string[];   dropSpaces(keys: string[]): void;                   // never coverage
```

- Produces (`worker.ts`): `abstract class GongConnectorGroup<E> extends ConnectorGroup<E>` with one RPC method `gong(method, args)`, and `workerStore(groups)` returning `(ctx: GroupContext) => AsyncGongStore`.

Desired readers, by spec:

| spec                 | readers                                                                                                  |
| -------------------- | -------------------------------------------------------------------------------------------------------- |
| `coverage`           | `rules.viewers(user, workspace, "calls")`                                                                |
| `calls`, not private | through the coverage of each of `people`, or of nobody in particular if there are none                   |
| `calls`, private     | `people` who `readsOwn` in the workspace                                                                 |
| `scorecards`, `call` | the same as its `call`                                                                                   |
| `scorecards`, others | the managers above `user`, them and `user`, or `user`; each only if they read `call`                     |
| `stats`              | users who cover `user` for `insights` in **every** one of `workspacesOf(user)`; nobody if there are none |
| `coachings`          | users who cover each of `people` for `coaching` in the workspace                                         |
| `tasks`              | `user`, if active                                                                                        |
| `catalog`            | active users with a profile in the workspace, or in any                                                  |

- [ ] **Step 1: Write the failing store tests:** new readers are listed by `toApply` until `applied` names their version; a change after the read stays listed; equal readers are not marked; linking an identity changes `readers().users`; `touch` marks again.
- [ ] **Step 2: Write the failing placement tests** (testkit `FakePear`):

```ts
it("leaves the old space before it writes the new one", ...);        // order of pear.calls
it("takes every moved record out before it writes any", ...);        // two calls moving in one batch
it("finds and clears a copy left by a crash after the write", ...);  // fail once after putRecords, then place elsewhere
it("does not write an unchanged record again", ...);
it("creates a call's coverage spaces before the call's space is applied", ...);
it("deletes a space with nothing left in it", ...);
it("writes nothing for a statistic no one covers in both workspaces", ...); // space exists, effectiveReaders []
```

- [ ] **Step 3:** Run them. Expected: FAIL.
- [ ] **Step 4:** Implement. Tables are prefixed `gong_`. `users` is staged through `state.stageReaders(key, ids)` inside the store, so a change to many spaces is one call. `placeAll` works in this order: read `locations`; delete from every other space, then `deleted`; create missing spaces (coverage first), then `addSpaces`; `willWrite`; `putRecords` grouped by space where the hash differs; `wrote`. Coverage, stats, tasks and catalog spaces are memberspaces; the rest are relationspaces.
- [ ] **Step 5:** Run the tests and `tsc`. Expected: pass.
- [ ] **Step 6:** Commit `gong: store, spaces and placing records`.

### Task 5: Users, profiles and readers

**Files:**

- Create: `src/people.ts`, `src/handlers.ts`
- Test: `test/people.test.ts`

**Interfaces:**

- Consumes: Tasks 2–4; `createIdentities`.
- Produces:

```ts
export interface PassRun {
  ctx: GroupContext<"content">;
  store: AsyncGongStore;
  client: GongClient;
  now: number;
  cursor?: unknown;
}
export type Step = { done: true } | { cursor: unknown };
export function peoplePass(run: PassRun): Promise<Step>; // one step
export type GongBody =
  | { t: "tick"; now?: PassName[] }
  | { t: "apply"; keys: string[] }
  | IdentityContentBody
  | IdentityAccessBody;
export interface GongOptions {
  store(ctx: GroupContext): AsyncGongStore;
  now?: () => number;
  sleep?: (ms: number) => Promise<void>;
}
export function createGongConnector(o: GongOptions): Connector<GongBody>;
export function identitiesSet(map: Record<string, Did>): Work[];
```

- [ ] **Step 1: Write the failing tests:**

```ts
it("keeps the last readers when reading profiles fails halfway", ...);
it("gives a new manager their reports' calls without moving a call", ...); // no putRecords or deleteRecords
it("closes calls to someone whose profile becomes none", ...);
it("closes a private call to an attendee who is deactivated", ...);
it("links active Gong users to members by email, without asking Gong", ...);
it("applies readers a crash left unapplied", ...);                         // drop the queued apply, tick again
it("ignores an apply for a space deleted meanwhile", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement `peoplePass`: read all users, workspaces, each workspace's profiles and each profile's users; only then `setPeople`; then recompute `desiredReaders` for every stored space but non-private `calls` and `scorecards` with readers `call`, 500 at a time, into `setReaders`; then enqueue `identities.match`. An access level Gong does not return is `none`.
- [ ] **Step 4:** Implement the `apply` handler, at most 25 keys a message. For each key take `nextGeneration`, then `store.readers(key)`, then `setMembers` or `setReadRelations` with the guard, then `applied`. A missing space is ignored. `identities.set` restages with `store.touch(stagedSpaces(changed))` and enqueues `apply`.
- [ ] **Step 5:** Run the tests with the harness, plain and with `shuffle` seeds 1–5. Expected: pass, no `violations`.
- [ ] **Step 6:** Commit `gong: readers from profiles and reporting lines`.

### Task 6: Calls and transcripts

**Files:**

- Create: `src/calls.ts`
- Modify: `src/store.ts`
- Test: `test/calls.test.ts`

**Interfaces:**

- Consumes: `PassRun`, `Step`, `placeAll`, `removeAll`.
- Produces: `recentPass`, `monthPass`, `allPass`, `backfillPass`, each `(run: PassRun) => Promise<Step>`; and on the store:

```ts
noteCalls(rows: { id: string; started: string; workspace: string }[]): void;
call(ids: string[]): { id: string; key?: string; transcript: boolean; contentAt: number }[];
gotTranscript(ids: string[]): void;   gotContent(ids: string[]): void;   forgetCalls(ids: string[]): void;
beginWindow(pass: string): number;    sawCalls(pass: string, ids: string[]): void;
unseenCalls(pass: string, range: Range, begun: number): string[];   // known before begun, started in range, not seen
since(): string;   setSince(iso: string): void;   backfilledTo(): string | undefined;   setBackfilledTo(iso: string): void;
```

- [ ] **Step 1: Write the failing tests:**

```ts
it("puts a call in the space of its owner and attendees", ...);
it("gives someone invited who did not attend nothing", ...);
it("treats a call with no private flag as private", ...);
it("lets neither a manager nor a viewer with all read a private call", ...);
it("takes a call made private out of its space before any other write", ...);
it("stores no CRM fields and no media", ...);
it("asks again for a transcript that was not ready", ...);
it("deletes nothing when a listing fails halfway", ...);
it("starts the window again when the cursor expired, and deletes nothing", ...);
it("keeps a call that moved to another date", ...);                 // unseen in its window, but Gong has it by id
it("deletes a call Gong no longer has, with its transcript and scorecards", ...);
it("lists without content when a page is too large, then reads content by id", ...);
it("goes back month by month, newest first, to the chosen date", ...);
it("reads further back when the date moves back, and keeps calls when it moves forward", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement one step as one listing page and what it needs:
  1. Work out each call's spec: `private: metaData.isPrivate !== false`; `people`: `primaryUserId` and each party with a `userId` whose `methods` include `Attendee`.
  2. `removeAll` every call, transcript and scorecard whose space changes, and set the scorecards pass due.
  3. Fetch content by id where the page came without it and the call is new, moved, or (in `recentPass`) last read over 4 hours ago. Then `placeAll`.
  4. Fetch and place missing transcripts: always in `recentPass` and `backfillPass`; otherwise only for calls that are new, moved, or under 30 days old.

  At a window's end, ask for `unseenCalls` by id, remove those Gong does not return, and place the rest.

- [ ] **Step 4:** Windows. `recentPass`: the last 2 days, with content. `monthPass`: the last 30 days, without. `allPass`: from now back to `backfilledTo`, a calendar month (UTC) at a time, without. `backfillPass`: from `backfilledTo` (or now) back to `since`, a month at a time, with content; it is done when they meet. `since` defaults to one year before the first tick.
- [ ] **Step 5:** Run the tests, plain and shuffled. Expected: pass, no `violations`.
- [ ] **Step 6:** Commit `gong: calls and transcripts`.

### Task 7: The schedule and the allowance

**Files:**

- Create: `src/schedule.ts`
- Modify: `src/store.ts`, `src/handlers.ts`
- Test: `test/schedule.test.ts`

**Interfaces:**

- Produces:

```ts
export type PassName =
  | "people"
  | "recent"
  | "month"
  | "scorecards"
  | "catalog"
  | "stats"
  | "coaching"
  | "tasks"
  | "all"
  | "backfill";
export const PASSES: readonly {
  name: PassName;
  everyMs: number;
  share: number;
  run(r: PassRun): Promise<Step>;
}[]; // in priority order
export function tick(
  o: GongOptions,
  ctx: GroupContext<"content">,
  now?: PassName[],
): Promise<void>;
export function crawlStart(): Work[]; // a tick, identities.match, identities.access
export function poll(): Work[]; // a tick
export function syncNow(): Work[]; // a tick with people and recent due
export interface GongStatus {
  since: string;
  backfilledTo?: string;
  firstSyncDone: boolean;
  requestsToday: number;
  passes: {
    name: PassName;
    finishedAt?: number;
    tookMs?: number;
    error?: string;
  }[];
}
```

- Store: `pass(name)`, `savePass(name, row)`, `spend(name, share): boolean` (a UTC day's count), `pauseUntil(ms)`, `status(): GongStatus`.

| pass         | every      | requests a day |
| ------------ | ---------- | -------------- |
| `people`     | 1 h        | 400            |
| `recent`     | 15 min     | 600            |
| `month`      | 4 h        | 500            |
| `scorecards` | 24 h       | 100            |
| `catalog`    | 24 h       | 50             |
| `stats`      | 24 h       | 50             |
| `coaching`   | 24 h       | 100            |
| `tasks`      | 24 h       | 300            |
| `all`        | 24 h       | 900            |
| `backfill`   | until done | 2,000          |

- [ ] **Step 1: Write the failing tests** (a fake clock; stub passes for the first six):

```ts
it("runs due passes in order and resumes one from its cursor", ...);
it("stops a pass at its share and still runs the others", ...);
it("stops a tick after 40 requests", ...);
it("sends at most one request a second", ...);                           // the sleeps asked for
it("lets only one tick run", ...);                                       // a second returns while the lease is held
it("leaves a pass that fails for an hour, and runs the rest", ...);      // GongRefused; error in status()
it("stops when Gong limits it, until Retry-After", ...);                 // no thrown error, no request before then
it("stops when pear refuses the connection, and keeps every reader", ...); // ConnectionUnavailable, NotAuthorized
it("closes a call made private while a first sync is running", ...);     // real passes, 3 months of backfill left
it("never exceeds 3,000 requests a day once the first sync is done", ...); // sum of shares
it("runs nothing else until users and profiles were read once", ...);
it("finishes a users pass it began, past its share", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. A tick takes the SDK lease `tick` for 10 minutes and releases it in `finally`. It first enqueues `apply` for all of `toApply`, then runs steps until nothing is due, 40 requests have gone, or it is paused, and enqueues `apply` again. `GongClient.before` waits out the second and calls `spend`; no share left throws an internal `OutOfShare` that ends the step with its saved cursor. A pass's next due time counts from when it started. No other pass runs until `people` has succeeded once. A `people` pass that has begun is not stopped by its share: cut off, it would start over and might never finish.
- [ ] **Step 4:** Run the whole package's tests and `tsc`. Expected: pass.
- [ ] **Step 5:** Commit `gong: the schedule and the daily allowance`.

### Task 8: Scorecards, statistics and coaching

**Files:**

- Create: `src/scorecards.ts`, `src/stats.ts`
- Modify: `src/schedule.ts`
- Test: `test/scorecards.test.ts`, `test/stats.test.ts`

**Interfaces:**

- Produces: `scorecardsPass`, `statsPass`, `coachingPass`, each `(run: PassRun) => Promise<Step>`.

- [ ] **Step 1: Write the failing tests:**

```ts
it.each([
  // visibility, who reads it: rep r1, manager m1, m1's manager vp, peer r2 with "all", reviewer m1
  ["PUBLIC", ["m1", "r1", "r2", "vp"]],
  ["MANAGERS", ["m1", "vp"]],
  ["MANAGERS_AND_REVIEWEE", ["m1", "r1", "vp"]],
  ["PRIVATE", ["m1"]],
  ["OPT_IN_USERS", ["m1"]],
  ["SOMETHING_NEW", ["m1"]],
])("a %s scorecard is read by %j", ...);
it("lets no manager read a scorecard on a report's private call", ...);
it("gives an automatic scorecard with no reviewer and PRIVATE to nobody", ...);
it("skips a scorecard whose call is not mirrored", ...);
it("moves a scorecard when its call becomes private", ...);
it("needs a viewer to cover the user in every workspace for statistics", ...);
it("keeps one record a user a month, and replaces only the current month", ...);
it("fixes a month once read two days after it ended", ...);
it("never asks for a day that has not begun in the company's time zone", ...); // toDate at most today at UTC−12
it("asks for coaching by senior manager", ...);                               // vp asked about; m1's record returned
it("shows coaching only to those who cover the manager and everyone in it", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. Scorecards: page over `since` to now; `parent` is the call id; the id is `answeredScorecardId`; remove those no longer listed once a pass is complete, like calls. Statistics and coaching: months from `since`, record keys `<userId>:<YYYY-MM>` and `<managerId>:<workspace>:<YYYY-MM>`; the months that are fixed are kept in the store. A senior manager is anyone with a report who has reports. Coaching with no people in it is not stored.
- [ ] **Step 4:** Run the tests and `tsc`. Expected: pass.
- [ ] **Step 5:** Commit `gong: scorecards, statistics and coaching`.

### Task 9: Catalog and tasks

**Files:**

- Create: `src/catalog.ts`
- Modify: `src/schedule.ts`
- Test: `test/catalog.test.ts`

**Interfaces:**

- Produces: `catalogPass`, `tasksPass`, each `(run: PassRun) => Promise<Step>`.

- [ ] **Step 1: Write the failing tests:**

```ts
it("puts each workspace's settings in its catalog, read by those with a profile there", ...);
it("puts users, call outcomes and company flows in the company's catalog", ...);
it("mirrors no personal or shared flow", ...);
it("skips a setting that names no workspace", ...);
it("removes a deleted tracker, but not when listing trackers fails", ...); // the other settings still update
it("looks for a user with Gong Engage to list flows as, and remembers them", ...); // 403 for the first two
it("reads tasks only for linked, active users", ...);
it("asks a user without Gong Engage again only after a week", ...);
it("removes a task Gong no longer lists", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. Each list is placed and tidied on its own, so one failing does not hold up another; a 400, 403 or 404 leaves what is there. Trackers are `aiTracker` or `keywordTracker` by the list they arrive in. Try at most 10 users for flows. `tasksPass` does one user and workspace a step.
- [ ] **Step 4:** Run the package's tests and `tsc`. Expected: pass.
- [ ] **Step 5:** Commit `gong: catalog and tasks`.

### Task 10: Gong in the app

**Files:**

- Create: `typescript/apps/app/src/server/connectors/gong.ts`, `src/server/fns/gongConnector.ts`, `src/components/connectors/GongConnector.tsx`
- Modify: `src/server/connectors/{catalog,host}.ts`, `src/server/entry.ts`, `src/lib/queries/connectors.ts`, `src/routes/_member/g.$org/connectors.tsx`, `wrangler.jsonc`, `worker-configuration.d.ts`, `package.json`, `pnpm-lock.yaml`
- Test: `test/connectorCatalog.test.ts`, `test/connectorHost.test.ts`, `test/gongConnector.test.ts`

**Interfaces:**

- Consumes: `createGongConnector`, `crawlStart`, `poll`, `syncNow`, `identitiesSet`, `GongStatus`, `GongConnectorGroup`, `workerStore`.
- Produces: catalog entry `{ id: "gong", name: "Gong", provider: "gong.io", actions: ["proxy"] }`; bindings `GONG_CONNECTOR`, `GONG_CONNECTOR_REGISTRY`, `GONG_CONNECTOR_ACCESS`, `GONG_CONNECTOR_CONTENT`; queues `connector-gong-access`, `connector-gong-content` with `-dlq` queues, as Drive's; a new migration tag after the last; server functions `getGongConnector`, `linkGongIdentities`, `syncGongConnector`, `setGongSince`, all needing `configureConnectors`.

- [ ] **Step 1: Write the failing tests:** the catalog lists Gong and its scope is `credential:gong.io?action=proxy`; the host sends `poll()` on the short cron; `setGongSince` refuses a date in the future and a caller without `configureConnectors`; the view lists users from the store without a request to Gong; and `gongProgress(status, now)` gives:

```ts
[
  "First sync: calls back to March 2026 so far, going back to December 2025", // running
  "Up to date. Every call is checked again once a day", // done, last full check ≤ 24 h
  "Checking every call again takes 2 days", // tookMs > 24 h, rounded up
  "Gong refused a request: <error>",
]; // a pass's error
```

- [ ] **Step 2:** Run `npx vitest run`. Expected: the new tests FAIL.
- [ ] **Step 3:** Implement as Drive's module, function file and card. Beside "Sync now", the card has a "Mirror calls from" select: last 3 months, last year (the default), last 2 years, everything. "Everything" is 1 January 2015. A shorter choice removes nothing, and the card says so. Text for `nextStep`: available, "Authorize the connectors above and sign in to Gong as a tech admin on Habitat's consent page."; unavailable, "Habitat has no Gong integration for this organization yet. An admin adds the organization's own on Habitat's client page."
- [ ] **Step 4:** Run the app's vitest and `npx tsc --noEmit -p .`. Expected: pass, apart from the existing error in `docs.$docId.tsx`.
- [ ] **Step 5:** Commit `app: the Gong connector`.

### Task 11: End to end

**Files:**

- Create: `e2e/tests/gong-connector.spec.ts`
- Modify: `e2e/compose.yaml` (`fake-gong` on port 4320, `HABITAT_GONG_HOST: fakegong.habitat-e2e.dev`, client id and secret, `APP_CONNECTORS`), `e2e/Caddyfile`, `e2e/chalk.Dockerfile`, `e2e/harness/{pear,global-setup}.ts`; `docs/superpowers/specs/2026-12-22-gong-connector-design.md`; `docs/superpowers/plans/2026-12-16-connectors-findings.md`

- [ ] **Step 1: Write the spec.** A company where `m` manages `r`; `m` has `report-to-them`; `r` and the outsider `o` have `own`; `r` has an open call with a transcript, and a private one. Three members sign in.
  1. The admin connects Gong at the consent page, and the card says "Running".
  2. The admin links the three Gong users; "Links saved" shows.
  3. `r` sees both calls and the transcript, `m` only the open call, `o` neither.
  4. The open call is made private through the fake; after "Sync now", `m` no longer sees it and `r` still does.
- [ ] **Step 2:** Run it with the sandbox compose file. Expected: pass. Then run every connector's spec. Expected: pass.
- [ ] **Step 3:** Update the design: rulings 2–6 where they change a statement, `gong.coachings` for `gong.coaching`, and status "built". Add what was learned to the findings.
- [ ] **Step 4:** Commit `e2e: the Gong connector`.

## Verification

Each task ends with its own tests. Before the last push, run in parallel: `go build ./... && go test ./lexicons/... ./internal/...`; vitest and `tsc` in every package under `typescript/connectors/` and in the app; the connector e2e specs.

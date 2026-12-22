# Salesforce Connector Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Mirror a company's Salesforce records into its spaces, so each member who connects Salesforce reads exactly the records and fields Salesforce shows them.

**Architecture:** A new package, `typescript/connectors/salesforce`, hosted by the app like the other connectors. A cron queues one `tick`. Under a lease, the tick spends a daily share of the org's API calls on resumable steps: listing what each connection can read, polling for edits, and placing records in spaces. Content work reads Salesforce, writes records and stores each space's readers; access work only copies stored readers to pear.

**Tech Stack:** TypeScript, Cloudflare Workers (Durable Objects with SQLite, Queues, crons), vitest, the connector SDK and testkit, Go (one change to pear's connection page), TanStack Start (app), Playwright and Docker compose (e2e).

**Spec:** `docs/superpowers/specs/2026-12-22-salesforce-connector-design.md`, on top of `docs/superpowers/specs/2026-12-15-external-connectors-design.md`.

## Global Constraints

- One commit per task; no force-push, no rebase of pushed commits.
- **Nobody sees a record, or a field of a record, that Salesforce would not show them.** Only an answer Salesforce gave through a member's own connection makes them a reader.
- Every member reads at most one copy of a record. A record leaves its old spaces before it is put in new ones.
- Record values are Salesforce's own objects through `toRecordValue`; the record key is the 18-character id; no Habitat DIDs in records except in `salesforce.identity`.
- Spaces are created with no readers. Content work never sets readers; access work never writes records.
- At most 20% of the org's daily API calls. A round starts at most every hour. The poll runs every 15 minutes. A connection's last known readers last 24 hours after its last complete listing. A choice of objects whose rounds would take over 12 hours is refused.
- `ConnectionUnavailable` means that connection reads nothing now. `PearError` `NotAuthorized` changes no space and no reader, and stops the 24 hours.
- Pear's proxy returns at most 5 MB and answers 502 `UpstreamFailure` above it. Do not raise the limit.
- TypeScript under `typescript/connectors/` is hand-formatted at about 100 columns; app files, lexicon JSON and docs use prettier. Go follows `.claude/rules/go-*.md`.
- Do not run `pnpm install` (it drifts the lockfile): add the importer entry to `pnpm-lock.yaml` and the `node_modules` symlinks by hand, as Notion's are.
- Never skip a test. Tests inject the clock; none waits on real time.
- `external/airbyte` and Onyx `ee` are for ideas only; copy none of their code.

## Rulings

Decisions the design left open, or that Salesforce's API forced.

1. **The allowance comes from the `Sforce-Limit-Info` header** every REST response carries (`api-usage=used/limit`), not from `/limits`, which needs the "View Setup and Configuration" permission most members lack. The connector counts its own calls over the last 24 hours, and also stops while the whole org has used 90% of its calls.
2. **A space holds one object, in one field view.** Its readers are connections, one bit each; pear is given the members behind those that are live. Changing one object's access then never splits another's space.
3. **A space takes no new contents while a change to its readers is waiting to be applied.** Otherwise someone about to lose the space could read them. The record waits for the next tick.
4. **More fields left out:** `LastViewedDate`, `LastReferencedDate`, `MayEdit` and `UserRecordAccessId` say something about whoever asked, and `base64` fields hold file contents.
5. **Changed fields.** When every connection of a view gains the same fields, its spaces keep their records, which are read again in place. Any other change of view moves the readers concerned to other copies, and they miss those records until the copies are written.
6. **A connection that cannot be asked about an edited record stops reading that record** until the next round, rather than holding the edit back for everyone.
7. **Range checks rest on ids coming back in order**, which Salesforce does not promise in writing. Every page is checked; one out of order fails that listing, shows an error, and removes nobody.
8. **One connection counts per member**, the oldest live one to the chosen org, so nobody gets two copies.
9. **A connection that goes and comes back is a new one**: it is listed again before it reads anything.
10. **Sandboxes need a small change to pear:** its connection page passes on the sign-in host only if the provider allows it, and shows it.

## Review Focus

1. A record edited while a round is running, after some connections listed it: nobody is given the new contents on the strength of having listed the old.
2. A record deleted in Salesforce from a space of thousands: it goes, and nobody else's view of that space changes.
3. An object with hundreds of custom fields or long text: requests stay under the URL limit and responses under 5 MB, by halving.
4. A bulk load that gives thousands of records the same `SystemModstamp`: the poll moves past them.
5. A member who shares two Salesforce connections, or whose connection is to another org: they read one copy, or are told theirs is ignored.

## Running beside the Gong plan

Each plan runs in a worktree and branch of its own, and is merged into `claude/external-connectors-design` by the controller. Both change the permission-set lexicons, the generated code, the app's connector files, and the e2e harness.

- After both first tasks: merge them, resolve the JSON by keeping both sets of entries, and generate the code again rather than merging it.
- The app tasks (Gong 10, Salesforce 9) and e2e tasks (Gong 11, Salesforce 10) do not overlap in time: whichever plan arrives first is merged before the other starts its own.
- Fixed now to avoid clashes: the Durable Object migration is `v10` for Gong and `v11` for Salesforce, swapped if Salesforce is merged first; the fakes listen on 4320 (Gong) and 4330 (Salesforce).

## File Structure

```
typescript/connectors/sdk/src/shared-connections.ts   requests through any shared connection (from Notion)
typescript/connectors/salesforce/
  package.json, tsconfig.json     as Notion's (exports ".", "./worker", "./testing")
  src/bits.ts                     sets of connections as hex strings: pure
  src/objects.ts                  defaults, exclusions, lexicon names, mirrored fields, views: pure
  src/source.ts                   SalesforceClient over SourceFetch: Composite, queries, errors
  src/store.ts                    SalesforceStore: connections, listings, records, spaces
  src/plan.ts                     which spaces change readers and which records move: pure
  src/place.ts                    carrying a plan out: fetch, delete, put
  src/connections.ts              the group's connections, their org, user and views
  src/rounds.ts                   listing, losses, the end of an object
  src/poll.ts                     edits and new records; asking every connection
  src/schedule.ts                 allowance, tick, estimate, status
  src/handlers.ts, src/index.ts   createSalesforceConnector, exports
  src/worker.ts                   SalesforceConnectorGroup (Durable Object)
  src/testing/{fake-salesforce,server,server-main}.ts
  test/*.test.ts                  one per source file, and server.test.ts
```

---

### Task 1: The space lexicon, and shared connections in the SDK

**Files:**

- Create: `lexicons/network/habitat/connector/salesforce/records.json`, `typescript/connectors/sdk/src/shared-connections.ts`
- Modify: `lexicons/network/habitat/{authGroup,authMember}.json` and generated Go, TypeScript and OpenAPI; SDK `src/{index,worker}.ts`; Notion `src/{source,worker,index}.ts`; the app's `src/server/connectors/notion.ts` and tests only where a name they import moved
- Test: `typescript/connectors/sdk/test/shared-connections.test.ts`

**Interfaces:**

- Produces space type `network.habitat.connector.salesforce.records` (`key: "any"`, shaped like `notion/pages.json`), whose collections are every record lexicon in that folder except `identity`.
- Produces in the SDK:

```ts
export interface SharedSources {
  /** The provider's connections the group's session may use. */
  connections(): Promise<UsableConnection[]>;
  fetch(connection: string): SourceFetch;
}
// @habitat-network/connector-sdk/worker
export type ConnectionResult; // moved from Notion unchanged
export abstract class SharedConnectionsGroup<E> extends ConnectorGroup<E> {
  sharedConnections(provider: string): Promise<UsableConnection[]>;
  sharedRequest(
    connection: string,
    req: SourceRequest,
  ): Promise<ConnectionResult>;
}
export function sharedWorkerSources<G extends SharedConnectionsGroup>(
  groups: DurableObjectNamespace<G>,
  provider: string,
): (ctx: GroupContext) => SharedSources;
```

- [ ] **Step 1:** Write `records.json`. The description says: records of one Salesforce object read by the same members through the same fields; the key is a random id that means nothing. Add entries for `records` and `identities` beside Notion's: `authGroup.json` with `action` and `manage` both `["create","update","delete"]`, `authMember.json` with `action` `["read"]`.
- [ ] **Step 2:** Regenerate: `go run ./cmd/lexgen`; in `typescript/api`, `pnpm exec lex build --lexicons ../../lexicons --out ./src/generated --clear --index-file --defs-export`; in `typescript/xrpc-openapi-gen`, `npx tsx main.ts && cp spec/api.json ../../api-docs/static/api.json`. Prettier on the JSON. Run `go build ./... && go test ./lexicons/... ./internal/scope/...`. Expected: pass.
- [ ] **Step 3: Write the failing SDK tests:**

```ts
it("tells an unusable connection from pear's own refusals across RPC", ...); // ConnectionUnavailable; PearError with status, error, message
it("asks pear for the named provider only", ...);
it("lets any other failure be retried", ...);
```

- [ ] **Step 4:** Move the code from Notion's `worker.ts`. `NotionConnectorGroup` extends `SharedConnectionsGroup` and adds nothing; `NotionSources` becomes an alias of `SharedSources`; Notion's `workerSources` calls `sharedWorkerSources(groups, NOTION_PROVIDER)`. Its behaviour does not change.
- [ ] **Step 5:** Run vitest and `tsc` in `sdk`, `notion` and the app. Expected: pass, with no Notion assertion changed.
- [ ] **Step 6:** Commit `connectors: shared connections move into the SDK; Salesforce's space type`.

### Task 2: Signing in to a sandbox

**Files:**

- Modify: `internal/credentials/provider.go`, `internal/credentials/connect.go`, `internal/credentials/providers/salesforce/provider.go`, `internal/oauthserver/connection_page.go`, `typescript/apps/pear-pages/src/pages/connections/connect.tsx`
- Test: beside each

**Interfaces:**

- Produces: `Provider.CheckLoginHost func(host string) error`, nil when the provider has no choice of host; `credentials.LoginHostParam = "loginHost"`, used by the Salesforce provider in place of its own constant; the link parameter `login_host` on `/ui/connections/connect`; page prop `loginHost: string`.

- [ ] **Step 1: Write the failing tests:**

```go
func TestConnectionPageCarriesTheLoginHost(t *testing.T)       // the redirect goes to test.salesforce.com
func TestConnectionPageRefusesALoginHostOffSalesforce(t *testing.T) // evil.example.com → the "link not valid" page
func TestConnectionPageRefusesALoginHostForOtherProviders(t *testing.T)
func TestReconnectSignsInAtTheConnectionsOwnHost(t *testing.T)  // no login_host in the link; the stored one is used
```

and in `connect.test.tsx`, `shows where the member will sign in` (text `Signing in at: test.salesforce.com`), and nothing when it is empty.

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. `connectLink` and `connectSubmit` carry `login_host`, `path()` keeps it, `checkConnectLink` checks it, and `connectionSubmit` puts it in `ConnectInput.Params`. A reconnect whose input names no host takes the stored connection's, in `credentials`.
- [ ] **Step 4:** Run `go test ./internal/credentials/... ./internal/oauthserver/...` and pear-pages' vitest. Expected: pass.
- [ ] **Step 5:** Commit `pear: connect a Salesforce sandbox`.

### Task 3: Objects, fields and views; Salesforce's API; a fake one

**Files:**

- Create: package files, `src/{bits,objects,source,index}.ts`, `src/testing/{fake-salesforce,server,server-main}.ts`
- Modify: `pnpm-lock.yaml` (importer entry)
- Test: `test/{bits,objects,source,server}.test.ts`

**Interfaces:**

- Produces:

```ts
// bits.ts: a set of connection slots (0, 1, 2 …) as lower-case hex without leading zeros; "" is empty
export type Bits = string;
export const bits: {
  of(slots: number[]): Bits;
  slots(b: Bits): number[];
  has(b: Bits, slot: number): boolean;
  add(b: Bits, slot: number): Bits;
  drop(b: Bits, slot: number): Bits;
  and(a: Bits, b: Bits): Bits;
  or(a: Bits, b: Bits): Bits;
};
// objects.ts
export const DEFAULT_OBJECTS: readonly string[]; // the design's 17
export const NOT_OFFERED: readonly string[]; // ContentDocumentLink, FeedItem, FeedComment
export function collectionOf(object: string): string; // its own lexicon's NSID, else …salesforce.record
export function offered(o: ObjectSummary): boolean;
export function listFilter(object: string): string | undefined; // Task, Event: "CreatedDate = LAST_N_DAYS:365"
export interface View {
  hash: string;
  fields: string[];
  dropped: string[];
} // names, sorted
export function viewOf(d: Describe): Promise<View | undefined>; // undefined: not queryable, or no Id or SystemModstamp
export function objectRecord(d: Describe, view: View): Record<string, unknown>;
// source.ts
export const SALESFORCE_PROVIDER = "salesforce.com";
export class SalesforceRefused extends Error {
  code: string;
} // e.g. INSUFFICIENT_ACCESS, INVALID_FIELD
export class SessionRefused extends ConnectionUnavailable {} // 401; 403 API_DISABLED_FOR_ORG or API_CURRENTLY_DISABLED
export interface Listed {
  id: string;
  stamp: string;
}
export type Part =
  | { kind: "list"; object: string; after?: string }
  | { kind: "changed"; object: string; since: Listed }
  | { kind: "among"; object: string; ids: string[] } // at most 400
  | { kind: "count"; object: string }
  | { kind: "fetch"; object: string; fields: string[]; ids: string[] }; // at most 200
export type PartResult =
  | { rows: Listed[]; done: boolean }
  | { count: number }
  | { records: Record<string, unknown>[] }
  | { error: SalesforceRefused };
export interface Usage {
  used: number;
  limit: number;
}
export class SalesforceClient {
  constructor(
    source: SourceFetch,
    onCall?: (usage?: Usage) => void | Promise<void>,
  );
  me(): Promise<{ org: string; user: string; email?: string; name?: string }>;
  orgName(): Promise<{ name: string; sandbox: boolean }>;
  objects(): Promise<ObjectSummary[]>;
  describe(
    objects: string[],
  ): Promise<Record<string, Describe | SalesforceRefused>>; // 5 a call
  run(parts: Part[]): Promise<PartResult[]>; // at most 5, one Composite call
}
```

- `FakeSalesforce` holds users, objects with fields, records, `share(record, user, on)`, `hideField(object, field, user)`, `hideObject(object, user)`, `edit(id, fields)` (moves `SystemModstamp`), `remove(id)`, `usage`, `failNext(user, match, status, body?)`, `requests`, and `source(user): SourceFetch`. It answers every query as its caller, refuses a field the caller cannot see with 400 `INVALID_FIELD`, and parses only the SOQL shapes above: any other is an error.
- `startFakeSalesforce({port, host, client})` adds `/services/oauth2/{authorize,token,userinfo}` and an admin API: `POST /admin/{users,records,share,edit}`.

- [ ] **Step 1: Write the failing tests:**

```ts
it("round-trips slots past 64", ...);                                   // [0, 5, 63, 64, 130]
it("offers no history, share, feed, tag, event, metadata, big or external object", ...);
it("gives Opportunity its own lexicon and Invoice__c record", ...);
it("mirrors no formula, roll-up, encrypted, base64 or per-user field", ...); // all named in dropped
it("gives two people the same view when only labels differ", ...);
it("names dropped fields, no child relationships and no hidden field in the object record", ...);
it("makes object and record values their lexicons accept", ...);         // a decimal amount, a null, an address
it("sends five queries as one call", ...);                               // Composite, allOrNone false
it("reports the usage header", ...);                                     // "api-usage=18/100000" → {used: 18, limit: 100000}
it("throws for a page whose ids are out of order", ...);
it("keeps the other parts when one is refused", ...);
it("splits fetches that are too large, down to one record", ...);        // PearError 502 UpstreamFailure "too large"
it("splits a describe that is too large", ...);
it("keeps a query's URL under 16,000 characters", ...);                  // 400 ids
it("leaves out a record the caller can no longer read from a fetch", ...); // null in the response
it("throws RateLimited on 403 REQUEST_LIMIT_EXCEEDED and on 503", ...);
it("throws SessionRefused on 401 and when the API is disabled for the user", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. Every path starts `/services/data/v64.0`. `run` posts to `/composite` with `allOrNone: false`; `list`, `changed`, `among` and `count` are GET queries, and `fetch` is a POST to `/composite/sobjects/<object>` (Salesforce allows five of these and queries together per call). `list` is `SELECT Id, SystemModstamp FROM X WHERE [filter AND] Id > '…' ORDER BY Id LIMIT 2000`; `done` is Salesforce's `done` and fewer than 2,000 rows. `changed` is `WHERE [filter AND] (SystemModstamp > s OR (SystemModstamp = s AND Id > 'id')) ORDER BY SystemModstamp, Id LIMIT 2000`. Ids go into SOQL only if they match `/^[A-Za-z0-9]{18}$/`, and object and field names only if they match `/^[A-Za-z][A-Za-z0-9_]*$/`. A single record too large to fetch is returned as missing and logged. Compound fields (`address`, `location`) are mirrored as sent.
- [ ] **Step 4:** Write the fake as the tests need it. `server.test.ts` signs two users in and shows they get different fields.
- [ ] **Step 5:** Run all, and `tsc`. Expected: pass.
- [ ] **Step 6:** Commit `salesforce: API client and a fake Salesforce`.

### Task 4: The store, and what moves

**Files:**

- Create: `src/{store,plan,worker}.ts`
- Test: `test/{store,plan}.test.ts`

**Interfaces:**

- Consumes: `Bits`, `View`, `Listed`; the SDK's `Sql`, `GroupState`, `SharedConnectionsGroup`.
- Produces (`plan.ts`):

```ts
export interface Space {
  id: number;
  key: string;
  object: string;
  view: string;
  readers: Bits;
  records: number;
  settled: boolean;
}
/** Records of an object that are in the same spaces and should have the same readers. */
export interface Lot {
  spaces: number[];
  readers: Bits;
  records: number;
}
export interface Plan {
  /** In place. narrow is stored before any record moves, widen after every move out. */
  narrow: { space: number; readers: Bits }[];
  widen: { space: number; readers: Bits }[];
  /** Where each lot's records belong; "new:<view>:<readers>" is a space to make. [] deletes them. */
  homes: { lot: Lot; to: (number | string)[] }[];
}
/** views: the live slots of each view of the object. Slots in no view read nothing. */
export function planObject(
  lots: Lot[],
  spaces: Space[],
  views: Record<string, Bits>,
): Plan;
```

- Produces (`store.ts`): `class SalesforceStore { constructor(sql: Sql, state: GroupState, now?: () => number) }`, and `AsyncSalesforceStore`, its methods made async:

```ts
// settings
org(): string | undefined;   setOrg(id: string | null): void;           // a change marks everything to be removed
objects(): string[];         setObjects(names: string[]): void;
// connections: a slot is never used twice
syncConnections(live: { id: string; member: Did }[]): { slot: number; id: string; member: Did }[]; // the slots in use
learn(slot: number, about: { org: string; user: string; email?: string; name?: string }): void;
connections(): ConnectionRow[];                                          // org, user, error, counts, member, slot
setView(slot: number, object: string, view: View | null, d?: Describe): void;
// records
page(slot: number, object: string, range: { after?: string; to?: string }, rows: Listed[]): number; // records now lost to someone
answered(slot: number, object: string, asked: string[], rows: Listed[]): void; // exact, for the ids asked
gains(object: string): void;                                             // what was listed becomes who should read
toCheck(object: string, limit: number): Listed[];   check(object: string, ids: string[]): void;
lots(object: string, only?: "changed"): Lot[];
inLot(object: string, lot: Lot, limit: number): (Listed & { written: boolean })[];
willWrite(object: string, ids: string[], spaces: number[]): void;        // adds to the spaces they may be in
placed(object: string, ids: string[], spaces: number[], readers: Bits, stamps: Record<string, string>): void;
forget(object: string, ids: string[]): void;
// spaces
spaces(object?: string): Space[];   addSpace(object: string, view: string): Space;
setReaders(rows: { space: number; readers: Bits }[]): void;   renameView(object: string, from: string, to: string): void;
readers(key: string): { version: number; users: Did[] } | undefined;     // members of the live slots among them
applied(key: string, version: number): void;   toApply(limit: number): string[];
emptySpaces(limit: number): Space[];   dropSpaces(ids: number[]): void;
```

- Produces (`worker.ts`): `abstract class SalesforceConnectorGroup<E> extends SharedConnectionsGroup<E>` with one RPC method `salesforce(method, args)`, and `workerStore(groups)`.

- [ ] **Step 1: Write the failing plan tests.** Slots A, B, C; views `full` and `less`.

```ts
it("makes one space for each view that reads a new lot", ...);        // {A,B} full, {C} less → 2 homes
it("changes a space in place when all its records change alike", ...); // no homes differ
it("keeps the largest part in place when a space parts ways", ...);
it("moves out what leaves before widening for what stays", ...);       // that space is in widen, not narrow
it("never offers a home whose readers are not exactly the group", ...);
it("puts records only in settled or new spaces", ...);                 // an unsettled match → a new space
it("deletes a lot nobody reads", ...);
it("drops slots with no view of the object", ...);
it("adds a member who can see everything without moving a record", ...);
```

- [ ] **Step 2: Write the failing store tests:**

```ts
it("takes a record missing from its range away from that connection only", ...);
it("says nothing about records past the end of a page", ...);
it("holds gains until told, and losses not at all", ...);
it("does not count a reader who listed an older version of a record", ...);   // stamp moved → toCheck
it("ignores a page older than what is known", ...);
it("keeps every space a record may be in until it is placed", ...);
it("lists a space to apply when a member's connection goes, and leaves records alone", ...);
it("gives a returning connection a new slot", ...);
it("uses one connection a member, the oldest", ...);
it("lists new readers until applied names their version", ...);
```

- [ ] **Step 3:** Run them. Expected: FAIL.
- [ ] **Step 4:** Implement. Tables are prefixed `sf_`. `sf_records` is `WITHOUT ROWID`, primary key `(object, id)`: `stamp`, `listed` and `target` (Bits), `spaces` (ids joined by commas), `written` (the stamp its copies hold), `flags`, with a partial index on `flags <> 0`. Listing rows change a row only when something differs. `lots` is one `GROUP BY spaces, target`. A space's `settled` is that its latest readers were applied, or that it never had any.
- [ ] **Step 5:** Run the tests and `tsc`. Expected: pass.
- [ ] **Step 6:** Commit `salesforce: the store, and working out what moves`.

### Task 5: Placing records

**Files:**

- Create: `src/{place,handlers}.ts`
- Test: `test/place.test.ts`

**Interfaces:**

- Consumes: Tasks 3 and 4.
- Produces:

```ts
export interface Run {
  ctx: GroupContext<"content">;
  store: AsyncSalesforceStore;
  now: number;
  client(slot: number): SalesforceClient;
  more(): boolean; // whether the tick may still make calls
}
/** Places an object's changed records. False: stopped early, call again. */
export function placeObject(
  run: Run,
  object: string,
  only?: "changed",
): Promise<boolean>;
/** The object records, one space per view. */
export function placeSchemas(run: Run, object: string): Promise<void>;
/** Every space and record of an object, or of all. */
export function removeObject(run: Run, object: string): Promise<boolean>;
export type SalesforceBody =
  | { t: "tick" }
  | { t: "apply"; keys: string[] }
  | IdentityContentBody
  | IdentityAccessBody;
export function createSalesforceConnector(
  o: SalesforceOptions,
): Connector<SalesforceBody>;
```

- [ ] **Step 1: Write the failing tests** (testkit harness, `FakeSalesforce`; the end state is read with `effectiveReaders`):

```ts
it("gives two members with different fields a copy each, of exactly their fields", ...);
it("fetches each copy through a connection that reads it", ...);
it("deletes a record from the spaces it leaves before it puts it in others", ...); // order of pear.calls
it("writes nothing into a space whose narrower readers are not applied yet", ...);  // written on the next call
it("widens a space only after the records that leave have left", ...);
it("does not write a record that changed after it was listed, and marks it to be checked", ...);
it("tries another reader when the first connection can no longer fetch a record", ...);
it("finishes a move a crash interrupted, leaving one copy", ...);                   // fail after deleteRecords, and after putRecords
it("deletes an empty space", ...);
it("stores a custom object as record, with an object record each view can read", ...);
it("removes an object no longer chosen", ...);
it("ignores an apply for a space deleted meanwhile", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement `placeObject`, in this order:
  1. Plan. Store `narrow` and enqueue `apply`.
  2. For each lot whose homes differ from its spaces, 500 records at a time. If the lot loses a reader, delete it from the spaces it leaves first, so that a failing fetch never keeps it readable. Fetch each copy; a record whose `SystemModstamp` is not the stored one goes to `check` instead. Delete it from the spaces it leaves, if not done yet. Then `willWrite`, `putRecords`, `placed`.
  3. Records staying where they are with new contents take the same path without a delete.
  4. Store `widen`, only for spaces every leaving record has left, and enqueue `apply`. Delete empty spaces.

  A lot whose home is unsettled, or whose move is unfinished, stays changed for the next call.

- [ ] **Step 4:** `apply` handles at most 25 keys a message: `nextGeneration`, `store.readers(key)`, `setMembers` with the guard, `applied`. Spaces are memberspaces (`createClosedSpace`).
- [ ] **Step 5:** Run the tests, plain and with `shuffle` seeds 1–5. Expected: pass, no `violations`.
- [ ] **Step 6:** Commit `salesforce: placing records`.

### Task 6: Connections and rounds

**Files:**

- Create: `src/{connections,rounds}.ts`
- Modify: `src/{store,handlers}.ts`
- Test: `test/{connections,rounds}.test.ts`

**Interfaces:**

- Consumes: `Run`, `placeObject`, `placeSchemas`, `SharedSources`, `createIdentities`.
- Produces:

```ts
/** Which connections there are, and each new one's org and user. No calls when nothing changed. */
export function refreshConnections(
  run: Run,
  sources: SharedSources,
): Promise<void>;
export function identitiesSet(map: Record<string, Did>): Work[];
/** One call's worth for each of up to `parallel` connections. True: the round is over. */
export function roundStep(run: Run, parallel: number): Promise<boolean>;
```

- Store: `beginRound(now)`, `round(): { startedAt: number; finishedAt?: number } | undefined`, `nextListings(slot): { object: string; after?: string }[]` (at most 5), `saveListing(slot, object, state: { after?: string } | "done" | { error: string })`, `finished(): string[]` (objects every connection is done with, not yet placed), `expired(now): void`, `pause(now)`, `resume(now)`.

- [ ] **Step 1: Write the failing tests:**

```ts
it("shows two members their own records", ...);
it("removes a record a member lost though it did not change, before the round ends", ...);
it("gives a new reader a record once every connection has listed that object", ...);
it("removes nobody past where a listing failed", ...);
it("deletes a record deleted in Salesforce, and changes no space's readers", ...);
it("moves no record when a member joins who sees everything", ...);
it("moves no record when a member unshares, and they read nothing at once", ...);
it("moves no record when an object is hidden from a member", ...);
it("takes a field away from a member without touching the others' copy", ...);
it("reads records again in place when everyone gains a field", ...);
it("keeps readers 24 hours after a connection's last complete listing, and no longer", ...);
it("does not count hours while pear says NotAuthorized, and changes nothing", ...);
it("keeps readers while Salesforce's limit is reached", ...);
it("ignores a connection to another org", ...);
it("syncs nothing until an org is chosen", ...);
it("removes everything when the org changes", ...);
it("links each connection's Salesforce user to its member, and others by email", ...);
it("resumes a round after a crash from its cursors", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. A round begins by describing every chosen object through every connection (a view, or none when the object is not queryable), then lists. Each connection keeps up to 5 objects going, one `run` a step. After each page with losses, `placeObject(…, "changed")` for that object. When every connection is done with or has failed an object: `gains`, `placeSchemas`, `placeObject`. `SessionRefused` and `ConnectionUnavailable` end a connection as unsharing does; other errors fail only its listing of that object. `Organization` and userinfo are asked once per new connection.
- [ ] **Step 4:** Run the tests, plain and shuffled. Expected: pass, no `violations`.
- [ ] **Step 5:** Commit `salesforce: rounds`.

### Task 7: Edits between rounds

**Files:**

- Create: `src/poll.ts`
- Test: `test/poll.test.ts`

**Interfaces:**

- Produces: `pollStep(run: Run): Promise<boolean>` (changed and new records of every object), `checkStep(run: Run): Promise<boolean>` (asks every connection about `toCheck`, then places). True: nothing left. Store: `polledTo(object): Listed | undefined`, `setPolledTo(object, to)`, `bestSlot(object): number | undefined` (most records listed).

- [ ] **Step 1: Write the failing tests:**

```ts
it("writes an edit without a round", ...);
it("asks every connection before writing a new record", ...);           // requests before the first putRecords
it("never gives new contents to someone who lost the record in the same edit", ...);
it("takes the record from a connection that cannot be asked, until the next round", ...);
it("asks again when the record changed once more before it was fetched", ...);
it("moves past 5,000 records with one stamp", ...);
it("picks up edits made while the last poll ran", ...);                 // starts 5 minutes before the last stamp
it("asks nothing when nothing changed", ...);                           // only the poll's own calls
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. The first `polledTo` is the start of the first round. Questions about different objects for one connection share a call. `checkStep` places an object's records only when every live connection has answered or failed for the batch. Records with an unchanged stamp are not checked.
- [ ] **Step 4:** Run the tests, plain and shuffled. Expected: pass, no `violations`.
- [ ] **Step 5:** Commit `salesforce: edits between rounds`.

### Task 8: The schedule, the allowance and the estimate

**Files:**

- Create: `src/schedule.ts`
- Modify: `src/{store,handlers,index}.ts`
- Test: `test/schedule.test.ts`

**Interfaces:**

- Produces:

```ts
export function crawlStart(): Work[]; // a tick, identities.match, identities.access
export function poll(): Work[]; // a tick
export function syncNow(): Work[]; // a tick with the poll and a round due
export function chooseObjects(run: Run, names: string[]): Promise<Estimate>; // throws when over 12 hours
export interface Estimate {
  hours: number;
  counts: Record<string, number>;
}
export interface SalesforceStatus {
  orgs: { id: string; name: string; sandbox: boolean; members: number }[];
  org?: string;
  objects: {
    name: string;
    label: string;
    custom: boolean;
    chosen: boolean;
    error?: string;
  }[];
  connections: {
    member: Did;
    user?: string;
    state: "reading" | "waiting" | "otherOrg" | "failed";
    error?: string;
  }[];
  round?: { startedAt: number; finishedAt?: number; tookMs?: number };
  polledAt?: number;
  calls: { today: number; allowed: number };
  paused?: "notAuthorized" | "budget" | "salesforceLimit";
}
export function status(store: AsyncSalesforceStore): Promise<SalesforceStatus>;
```

- [ ] **Step 1: Write the failing tests** (a fake clock):

```ts
it("polls first, then checks, then the round", ...);
it("stops at 20% of the org's daily calls and goes on as the hours pass", ...);
it("leaves a quarter of the allowance to the poll", ...);
it("stops while the org has used 90% of its calls", ...);
it("starts no round within an hour of the last one's start", ...);
it("lets only one tick run", ...);
it("stops a tick after 150 calls or 4 minutes", ...);
it("changes nothing when the admin lost the role, and goes on once another authorizes", ...);
it("applies readers a crash left unapplied", ...);
it("estimates 1.9 hours for 100 connections, 200,000 records and 200,000 calls a day", ...); // 20 even objects: (20 + 4) × 100 ÷ 1,250
it("refuses objects whose rounds would take over 12 hours, and keeps the last choice", ...);
it("refuses an object too large to count", ...);
```

- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. A tick holds the SDK lease `tick` for 10 minutes. Calls are counted by hour over the last 24; the first call of all learns the limit. The poll may use the whole allowance, a round three quarters of it. Up to 4 connections are asked at once. Estimate: calls a connection = `max(ceil(pages / 5), most pages of one object) + ceil(objects / 5)` with `pages` the sum of `ceil(count / 2000)`; `hours = connections × calls ÷ (0.15 × daily limit ÷ 24)`. Counts are the largest any of up to 5 connections report.
- [ ] **Step 4:** Run the whole package's tests and `tsc`. Expected: pass.
- [ ] **Step 5:** Commit `salesforce: the schedule and the allowance`.

### Task 9: Salesforce in the app

**Files:**

- Create: `typescript/apps/app/src/server/connectors/salesforce.ts`, `src/server/fns/salesforceConnector.ts`, `src/components/connectors/SalesforceConnector.tsx`
- Modify: `src/server/connectors/{catalog,host,memberConnect}.ts`, `src/server/entry.ts`, `src/lib/queries/connectors.ts`, `src/routes/_member/g.$org/connectors.tsx`, `wrangler.jsonc`, `worker-configuration.d.ts`, `package.json`, `pnpm-lock.yaml`
- Test: `test/connectorCatalog.test.ts`, `test/connectorHost.test.ts`, `test/salesforceConnector.test.ts`

**Interfaces:**

- Produces: catalog entry `{ id: "salesforce", name: "Salesforce", provider: "salesforce.com", actions: ["proxy"], memberConnections: true }`; bindings `SALESFORCE_CONNECTOR`, `SALESFORCE_CONNECTOR_REGISTRY`, `SALESFORCE_CONNECTOR_ACCESS`, `SALESFORCE_CONNECTOR_CONTENT`; queues `connector-salesforce-{access,content}` with `-dlq` queues; the migration tag named above; `memberConnectUrl({ …, loginHost?: string })`; server functions `getSalesforceConnector` and `setMySalesforceShared` for any member, and `setSalesforceOrg`, `setSalesforceObjects`, `syncSalesforceConnector`, which need `configureConnectors`.

- [ ] **Step 1: Write the failing tests:** the catalog's scope is `credential:salesforce.com?action=proxy`; the host sends `poll()` on the short cron; a member who cannot configure connectors gets no list of members, orgs or objects, and is refused by the three admin functions; `setSalesforceOrg` refuses an org no shared connection belongs to; the sandbox link carries `login_host=test.salesforce.com`; and the card's text is:

```ts
[
  "Pick which Salesforce organization to mirror.", // no org yet
  "Your Salesforce is a different organization from the one mirrored here, so it is not read.",
  "Your Salesforce profile does not allow API access. Ask your Salesforce admin for the “API Enabled” permission.",
  "Checking who can see what takes about 3 hours with these objects.",
  "These objects would take about 15 hours to check each time. Pick fewer: the limit is 12.",
  "An admin needs to authorize the connectors again. Nothing has been removed.",
  "Waiting: today's share of Salesforce API calls is used up.",
];
```

- [ ] **Step 2:** Run `npx vitest run`. Expected: the new tests FAIL.
- [ ] **Step 3:** Implement as Notion's module, function file and section. "Connect Salesforce" has a second link, "Connect a sandbox". Objects are checkboxes with a search field, defaults first. Changing the org or removing objects asks first and says their records will be removed from Habitat. Extract what the Notion and Salesforce sections share (my connection, share switch, members who share) only where both use it as it is.
- [ ] **Step 4:** Run the app's vitest and `npx tsc --noEmit -p .`. Expected: pass, apart from the existing error in `docs.$docId.tsx`.
- [ ] **Step 5:** Commit `app: the Salesforce connector`.

### Task 10: End to end

**Files:**

- Create: `e2e/tests/salesforce-connector.spec.ts`
- Modify: `e2e/compose.yaml` (`fake-salesforce` on port 4330, `HABITAT_SALESFORCE_HOST: fakesalesforce.habitat-e2e.dev`, client id and secret, `APP_CONNECTORS`), `e2e/Caddyfile`, `e2e/chalk.Dockerfile`, `e2e/harness/{pear,global-setup}.ts`; `docs/superpowers/specs/2026-12-22-salesforce-connector-design.md`; `docs/superpowers/plans/2026-12-16-connectors-findings.md`

- [ ] **Step 1: Write the spec.** Two members, `a` and `b`. Both can read opportunity X, but `Amount` is hidden from `b`; only `a` can read opportunity Y.
  1. The admin authorizes the connectors; `a` and `b` connect Salesforce and share it.
  2. The admin picks the org and leaves the default objects.
  3. `a` reads X with `Amount`, and Y. `b` reads X without `Amount`, one copy, and not Y.
  4. The fake gives Y to `b` and edits it; after "Sync now", `b` reads the new Y.
  5. `b` stops sharing; `b` reads nothing and `a` still reads both.
- [ ] **Step 2:** Run it with the sandbox compose file. Expected: pass. Then run every connector's spec. Expected: pass.
- [ ] **Step 3:** Update the design where the rulings change a statement (`/limits`, fields left out, pear's part), and set its status to "built". Add what was learned to the findings.
- [ ] **Step 4:** Commit `e2e: the Salesforce connector`.

## Verification

Each task ends with its own tests. Before the last push, run in parallel: `go build ./... && go test ./...` for the packages changed and `./lexicons/...`; vitest and `tsc` in every package under `typescript/connectors/`, in pear-pages and in the app; the connector e2e specs.

# Connectors Simplification Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Fix the logical issues found in the connectors review and remove the copy-and-adapt duplication, without changing what a connector mirrors or who can read it.

**Architecture:** Pear's credential store becomes the one place that checks a webhook is about the connection's own account. The connector SDK gains an identities module and a records module that the Slack, GitHub, Drive and reference connectors share. The app gains one `hostConnector` definition that produces each connector's queue, webhook, cron and start logic. Webhook intake stays in the app (see Ruling 1).

**Tech Stack:** Go (`internal/credentials`, `internal/pear`), TypeScript (`typescript/connectors/*`, `typescript/apps/app`), Cloudflare Workers Durable Objects and Queues, vitest, Playwright e2e.

**Spec:** `docs/superpowers/specs/2026-12-15-external-connectors-design.md`, with `docs/superpowers/specs/2026-12-18-credential-providers-design.md` and `docs/superpowers/specs/2026-12-18-notion-connector-design.md`. The review this plan implements is recorded as findings 134–140 in `docs/superpowers/plans/2026-12-16-connectors-findings.md` (Task 12 adds them).

## Global Constraints

- Branch `claude/external-connectors-design`; one commit per task; no force-push, no rebase of pushed commits.
- Go rules in `.claude/rules/go-*.md`: typedefs for IDs, `errors.Is`, no type assertions, flags parsed in `main`, tests use `testing` + `require` and are named `TestComponentWhatItTests`, never `time.Sleep`, fakes over mocks, test first.
- No record, space type, collection, record key, queue name, Durable Object class name or binding name changes. A connected group keeps working across the deploy with no migration.
- Never skip or disable a test. A connector's existing tests pass unchanged except where a task names the change.
- Lexicon changes regenerate Go (`lexgen` from the repo root), TypeScript (`typescript/api`: `pnpm exec lex build --lexicons ../../lexicons --out ./src/generated --clear --index-file --defs-export`) and OpenAPI (`typescript/xrpc-openapi-gen`: `npx tsx main.ts`, then copy `spec/api.json` to `api-docs/static/api.json`). Run prettier on edited lexicon JSON.
- Ideas from Onyx `ee` and `external/airbyte` only; none of their code.

## Rulings

1. **Webhook intake stays in the app.** The review proposed moving shared-app intake into pear. Pear can only verify for a caller holding a group session, and nothing lets the app authenticate to pear as itself, so pear-side intake needs a new app-to-pear trust path. The three problems it would solve are fixed more cheaply here: audit volume (Task 2), a stale route index (Task 4), and a missing account check (Task 1). Cost if wrong: several orgs on one workspace still verify once each.
2. **Server functions stay one file per connector.** TanStack Start extracts `createServerFn` calls at module top level, so a factory cannot create them. Shared bodies move to one module (Task 10); the files stay as thin exports.
3. **The reference connector stays in the catalog.** It is already off unless `APP_CONNECTORS` names it and pear runs with its test-providers flag. No change.
4. **Notion keeps its own reader model.** It already records each connection as an identity of its member. What it lacks is a prompt re-sync when a member shares or stops sharing, and bounded work per queue message (Task 11).

## Review Focus

1. A provider that declares `WebhookAccount` but no way to read the account from an event: pear must refuse to start, not accept every org's events.
2. A Slack event whose body has no `team_id`, or a GitHub delivery with no `installation`: refused, as today.
3. Pear unreachable while a connector starts: the group still gets its first crawl.
4. A group that was running before shared routing shipped, whose first shared webhook arrives before its next crawl: delivered, not dropped.
5. An identity source ID that is not a valid record key (an email): published under an escaped key, and an existing Slack or GitHub key is byte-for-byte unchanged.

---

## Part A: Logical fixes

### Task 1: The store checks a webhook's account

**Files:**
- Modify: `internal/credentials/provider.go`, `internal/credentials/use.go`
- Modify: `internal/credentials/providers/slack/provider.go`, `internal/credentials/providers/github/provider.go`, `internal/credentials/credtest/fake.go`
- Test: `internal/credentials/use_test.go`, `internal/credentials/provider_test.go`, the two providers' `provider_test.go`

**Interfaces:**
- Produces: `Provider.WebhookEventAccount func(body []byte) SourceAccountID` (the account an event names, or `""`); `credtest.Fake` reads it from the JSON body's `account` field.

- [ ] **Step 1: Write the failing tests**

```go
// use_test.go
func TestVerifyWebhookRefusesAnotherAccountsEvent(t *testing.T) {
	// fake provider: signature OK, connection param webhookAccount=A1
	err := store.VerifyWebhook(ctx, use, []byte(`{"account":"A2"}`), nil)
	require.ErrorIs(t, err, credentials.ErrInvalidSignature)
	// the audit event has outcome "denied", detail "wrong_account"
}
func TestVerifyWebhookRefusesAnEventNamingNoAccount(t *testing.T) {
	err := store.VerifyWebhook(ctx, use, []byte(`{}`), nil)
	require.ErrorIs(t, err, credentials.ErrInvalidSignature)
}
func TestVerifyWebhookAcceptsItsOwnAccountsEvent(t *testing.T) {
	require.NoError(t, store.VerifyWebhook(ctx, use, []byte(`{"account":"A1"}`), nil))
}
// provider_test.go
func TestNewRegistryRefusesAWebhookAccountWithNoEventAccount(t *testing.T) {
	p := valid(); p.WebhookAccount = func(credentials.Params) credentials.SourceAccountID { return "x" }
	_, err := credentials.NewRegistry(p)
	require.Error(t, err)
}
```

- [ ] **Step 2: Run them**

Run: `go test ./internal/credentials/ -run 'TestVerifyWebhook|TestNewRegistry'`
Expected: FAIL (`WebhookEventAccount` undefined).

- [ ] **Step 3: Implement**

- `provider.go`: add the field beside `WebhookAccount`. `NewRegistry` returns an error when exactly one of `WebhookAccount` and `WebhookEventAccount` is set.
- `use.go`: add `denyWrongAccount = "wrong_account"`. In `Store.VerifyWebhook`, after the verifier returns nil and when `p.WebhookAccount != nil`: `want := p.WebhookAccount(src.Params)`, `got := p.WebhookEventAccount(body)`; if `want == "" || got != want`, record outcome denied with `denyWrongAccount` and return `ErrInvalidSignature`.
- Slack: `WebhookEventAccount` reads `team_id`; delete the account check from `verifier.VerifyWebhook`.
- GitHub: `WebhookEventAccount` reads `installation.id` as a `json.Number` string; delete the wrapping `verifier` type and use `helpers.HMACWebhook` as the `Verifier` again.
- Move `TestVerifyWebhookRefusesAnotherWorkspace` and `TestGitHubProviderRefusesAnotherInstallationsWebhook` to assert on `WebhookEventAccount`'s return value; the refusal itself is now the store's test.

- [ ] **Step 4: Run** `go test ./internal/credentials/... ./internal/pear/handlers/credential/` — Expected: PASS.
- [ ] **Step 5: Commit** `credentials: the store checks a webhook is about the connection's account`

### Task 2: Successful webhook verifications are buffered audit events

**Files:**
- Modify: `internal/credentials/events.go`
- Test: `internal/credentials/events_test.go`

- [ ] **Step 1: Write the failing test** `TestRecordBuffersAnInternalConsumersVerifiedWebhook`: an `Event{Action: "verify", Outcome: "ok"}` from an internal consumer is not in the table until `store.Flush`, and a denied one is written at once.
- [ ] **Step 2: Run** `go test ./internal/credentials/ -run TestRecordBuffers` — Expected: FAIL.
- [ ] **Step 3: Implement:** `Event.buffered()` also returns true for `ActionVerify` (same outcome and consumer conditions).
- [ ] **Step 4: Run** `go test ./internal/credentials/` — Expected: PASS.
- [ ] **Step 5: Commit** `credentials: buffer the audit events of verified webhooks`

### Task 3: A connector starts even when its webhook route can't be read

**Files:**
- Modify: `typescript/apps/app/src/server/connectors/setup.ts`
- Test: `typescript/apps/app/src/server/connectors/setup.test.ts` (create if absent, beside the existing connector tests)

- [ ] **Step 1: Write the failing test** `startConnectors starts Slack when refreshing its webhook account fails`: the fake Slack module's `refreshSlackWebhookAccount` rejects; assert `enqueueSlack` was called with `slackCrawlStart()` and the returned state is `running`. Same for GitHub.
- [ ] **Step 2: Run** `pnpm vitest run src/server/connectors/setup.test.ts` — Expected: FAIL (`enqueueSlack` not called).
- [ ] **Step 3: Implement:** in both runners' `start`, catch the refresh's rejection and `console.error("slack: refreshing the webhook account failed", { org, error })`, as `crawlSlackGroups` does. (Task 9 replaces these runners; the test carries over.)
- [ ] **Step 4: Run** the test — Expected: PASS.
- [ ] **Step 5: Commit** `app: a connector starts when its webhook route can't be read`

### Task 4: A shared webhook for an unindexed account backfills the route index

**Files:**
- Modify: `typescript/connectors/sdk/src/group-object.ts` (the registry), `typescript/connectors/sdk/src/shared-webhook.ts`
- Modify: `typescript/apps/app/src/server/connectors/slack.ts`, `github.ts`
- Test: `typescript/connectors/sdk/test/shared-webhook.test.ts`, the registry's test

**Interfaces:**
- Produces: `ConnectorRegistry.groupsWithoutWebhookAccount(): Promise<string[]>` (registered groups with no row in `connector_webhook_accounts`); `setWebhookAccount(did, null)` now stores a row with an empty account instead of deleting it, so "asked, none" differs from "never asked"; `SharedWebhook.backfill?: () => Promise<void>`.

- [ ] **Step 1: Write the failing tests**

```ts
it("backfills once and routes when the account is unknown", async () => {
  const groups = vi.fn().mockResolvedValueOnce([]).mockResolvedValueOnce(["did:plc:a"]);
  const backfill = vi.fn().mockResolvedValue(undefined);
  const res = await routeSharedWebhook({ account: "T1", groups, backfill, deliver: async () => true });
  expect(backfill).toHaveBeenCalledTimes(1);
  expect(res.status).toBe(200);
});
it("does not backfill when the account has groups", ...);
it("lists a group as unasked until its account is set, even to none", ...); // registry
```

- [ ] **Step 2: Run** `pnpm vitest run test/shared-webhook.test.ts` in `typescript/connectors/sdk` — Expected: FAIL.
- [ ] **Step 3: Implement:** `routeSharedWebhook` calls `backfill` and re-reads `groups` once when the first read is empty. In the app, `backfill` refreshes each of `groupsWithoutWebhookAccount()` (errors logged, not thrown). `groupsForWebhookAccount("")` returns `[]`.
- [ ] **Step 4: Run** the SDK and app vitest suites — Expected: PASS.
- [ ] **Step 5: Commit** `connectors: a shared webhook backfills routes of groups never asked`

### Task 5: The proxy can return a binary body

**Files:**
- Modify: `lexicons/network/habitat/credential/proxy.json`, `internal/pear/handlers/credential/use.go`, generated Go, TypeScript and OpenAPI
- Modify: `typescript/connectors/sdk/src/credentials.ts`, `typescript/connectors/testkit/src/fake-pear.ts`
- Test: `internal/pear/handlers/credential/use_test.go`, `typescript/connectors/sdk/test/credentials.test.ts`

**Interfaces:**
- Produces: proxy input `responseEncoding?: "text" | "base64"` (default `text`); proxy output `encoding: "text" | "base64"`. SDK: `SourceRequestInit.binary?: boolean`, `SourceRequest.binary?: boolean`, `SourceResponse.encoding?: "base64"`; `sourceFetch` decodes a base64 body into the `Response`'s bytes.

- [ ] **Step 1: Write the failing tests:** Go `TestCredentialProxyReturnsABinaryBodyAsBase64` (upstream answers bytes `0xff 0x00 0x80`; output body is `/wCA`, encoding `base64`) and `TestCredentialProxyReturnsTextByDefault`. TS: `sourceFetch` with `{ binary: true }` yields a `Response` whose `arrayBuffer()` is those three bytes.
- [ ] **Step 2: Run** `go test ./internal/pear/handlers/credential/ -run TestCredentialProxy` — Expected: FAIL.
- [ ] **Step 3: Implement** the lexicon fields, regenerate, and encode in the handler. The 5 MiB cap applies to the bytes before encoding.
- [ ] **Step 4: Run** the Go package and the SDK and testkit vitest suites — Expected: PASS.
- [ ] **Step 5: Commit** `credentials: the proxy returns a binary response as base64 when asked`

---

## Part B: Remove duplication

### Task 6: Delete the SDK's standalone OAuth mode

**Files:**
- Delete: `typescript/connectors/sdk/src/oauth.ts`, `typescript/connectors/sdk/src/oauth-group.ts`
- Modify: `typescript/connectors/sdk/src/worker.ts` (two `export *` lines), `group-object.ts` (the comment at line 104 and the registry's `stateGet`/`stateSet`/`stateDel` with their table), `typescript/connectors/sdk/package.json` (drop dependencies only these files used)

- [ ] **Step 1: Confirm nothing uses it.** Run: `grep -rn "OAuthConnectorGroup\|handleConnect\|RegistryStateStore\|stateGet\|stateSet\|stateDel" typescript --include=*.ts --include=*.tsx -l | grep -v node_modules` — Expected: only files under `typescript/connectors/sdk/src`.
- [ ] **Step 2: Delete and fix imports.**
- [ ] **Step 3: Run** `npx tsc --build` and vitest in `connectors/sdk`, `connectors/notion` and `apps/app` — Expected: PASS, with only the one pre-existing tiptap type error in `routes/_member/g.$org/docs.$docId.tsx`.
- [ ] **Step 4: Commit** `connector-sdk: remove the standalone OAuth mode nothing uses`

### Task 7: SDK records module

**Files:**
- Create: `typescript/connectors/sdk/src/records.ts`, `typescript/connectors/sdk/test/records.test.ts`
- Modify: `typescript/connectors/sdk/src/index.ts`; the five connectors' `handlers.ts`

**Interfaces:**
- Produces:
  - `spaceUri(group: Did, type: string, skey: string): SpaceUri`
  - `membersSpace(group: Did): SpaceUri`, `metadataSpace(group: Did): SpaceUri`
  - `METADATA_SPACE_TYPE`, `MEMBER_EMAIL_COLLECTION`
  - `isSpaceNotFound(err: unknown): boolean`
  - `toRecordValue(v: unknown): unknown` (non-integer numbers become decimal strings)
  - `recordKey(sourceId: string): string` (characters outside `[A-Za-z0-9._:-]` become `~<hex>~`; this is Drive's `identityRkey`, moved)
  - `memberEmails(ctx: GroupContext): Promise<{ did: Did; email?: string }[]>` (`[]` when the metadata space does not exist)

- [ ] **Step 1: Write the failing tests:** `recordKey("U012AB")` is `"U012AB"`; `recordKey("a@b.co")` equals Drive's current output for it (copy the expected value from `connectors/drive/test`); `toRecordValue({ a: 1.5, b: [2, 0.1] })` is `{ a: "1.5", b: [2, "0.1"] }`; `memberEmails` returns `[]` on `SpaceNotFound` and rethrows anything else.
- [ ] **Step 2: Run** `pnpm vitest run test/records.test.ts` — Expected: FAIL (module missing).
- [ ] **Step 3: Implement** by moving the Slack and Drive bodies; each connector imports them and deletes its copy. Drive re-exports `recordKey as identityRkey` so its tests are unchanged.
- [ ] **Step 4: Run** every connector's vitest suite — Expected: sdk, reference 24, slack 96, github 24, drive 25, notion 26 all PASS.
- [ ] **Step 5: Commit** `connector-sdk: one records module for the helpers every connector copied`

### Task 8: SDK identities module

**Files:**
- Create: `typescript/connectors/sdk/src/identities.ts`, `typescript/connectors/sdk/test/identities.test.ts`
- Modify: `typescript/connectors/sdk/src/index.ts`; `handlers.ts` of slack, github, drive, reference

**Interfaces:**
- Consumes: Task 7's `recordKey`, `memberEmails`, `membersSpace`, `spaceUri`, `isSpaceNotFound`.
- Produces:

```ts
export type IdentityContentBody = { t: "identities.publish" };
export type IdentityAccessBody =
  | { t: "identities.set"; map: Record<string, Did> }
  | { t: "identities.access" }
  | { t: "identities.match" };
export interface SourceUser { id: string; email?: string }
export function matchByEmail(
  users: SourceUser[], members: { did: Did; email?: string }[],
): Record<string, Did>;
export interface IdentitiesSpec {
  spaceType: string;        // e.g. network.habitat.connector.slack.identities
  collection: string;       // e.g. network.habitat.connector.slack.identity
  /** The source's users eligible to be linked. Omit for no email matching. */
  users?(ctx: GroupContext<"access">): Promise<SourceUser[]>;
  /** Re-applies readers of the spaces staged for the changed source IDs. */
  restage(ctx: GroupContext<"access">, changed: string[]): Promise<void>;
}
export interface Identities {
  space(group: Did): SpaceUri;
  handleContent(ctx: GroupContext<"content">, body: { t: string }): Promise<boolean>;
  handleAccess(ctx: GroupContext<"access">, body: { t: string }): Promise<boolean>;
}
export function createIdentities(spec: IdentitiesSpec): Identities;
```

`handleContent` and `handleAccess` return false for a body that is not theirs. The identities space's skey is `"self"` and the access generation key is the one each connector uses today (`IDENTITIES_ACCESS_KEY`; confirm all four share one value before moving it, and pass it in the spec if they do not).

- [ ] **Step 1: Write the failing tests** against the testkit's fake pear:
  - `matchByEmail` maps a user to the one member with that email (case-insensitive), maps neither when two users share an email, maps none when two members share it.
  - publish writes one record per mapping with `rkey: recordKey(sourceId)` and value `{ $type, sourceId, did }`, deletes a record whose mapping is gone, and enqueues `identities.access`.
  - set calls `restage` with the changed IDs and enqueues `identities.publish`.
  - match never replaces an existing link, and does nothing when no member has an email.
  - access gives the identities space every member as reader, guarded by the generation.
- [ ] **Step 2: Run** `pnpm vitest run test/identities.test.ts` — Expected: FAIL (module missing).
- [ ] **Step 3: Implement,** moving Slack's `publishIdentities`, `identitiesSetHandler`, `identitiesMatchHandler` and `identitiesAccess`.
- [ ] **Step 4: Adopt in each connector,** one commit each, Slack first. Each keeps its exported `identitiesSet`, `identitiesMatch`, `suggestIdentities` and `identitiesSpace` (the app imports them); `suggestIdentities` becomes its own eligibility filter over `matchByEmail`:
  - Slack: users are `allUsers()` minus deleted, bots, app users and `USLACKBOT`; `restage` enqueues `channel.apply` per staged channel.
  - GitHub and Drive: their current filters and re-apply bodies.
  - Reference: no `users`.
- [ ] **Step 5: Run** each connector's suite after its adoption — Expected: PASS with no test edits. Then run the full e2e suite — Expected: 31 passed, and no `invalid rkey` in the pear log.
- [ ] **Step 6: Commit** per connector, e.g. `connector-slack: identities come from the SDK`

### Task 9: One hosted-connector definition in the app

**Files:**
- Create: `typescript/apps/app/src/server/connectors/host.ts`, `host.test.ts`
- Modify: `slack.ts`, `github.ts`, `drive.ts`, `notion.ts`, `reference.ts`, `setup.ts`, `entry.ts` in `typescript/apps/app/src/server`

**Interfaces:**
- Produces:

```ts
type Work<B> = { lane: Lane; body: B };
export abstract class AppConnectorGroup extends ConnectorGroup<Env> {} // pearFetch via sessionHosts
export interface HostDef<B> {
  id: ConnectorId;
  connector: Connector<B>;
  group(env: Env): DurableObjectNamespace;
  registry(env: Env): DurableObjectNamespace;
  queues(env: Env): LaneQueues<B>;
  queueNames: readonly [access: string, content: string];
  crawlStart(): Work<B>[];
  /** Work for the short cron; omit for none. */
  poll?(): Work<B>[];
  webhook?: {
    sharedPath: `/connectors/${string}/webhook`;
    /** An answer needing no verification (Slack's url_verification). */
    unverified?(payload: unknown): Response | undefined;
    accountOf(payload: unknown): string | undefined;
    toWork(request: Request, payload: unknown): Work<B>[];
  };
}
export interface Hosted<B> {
  id: ConnectorId;
  groupOf(env: Env, org: DidString): GroupStub;
  registryOf(env: Env): RegistryStub;
  enqueue(env: Env, org: DidString, work: Work<B>[]): Promise<void>;
  handleQueue(batch: MessageBatch<unknown>, env: Env): Promise<boolean>;
  crawlGroups(env: Env): Promise<void>;
  pollGroups(env: Env): Promise<void>;
  connection(env: Env, org: DidString): Promise<string | undefined>;
  running(env: Env, org: DidString): Promise<boolean>;
  start(env: Env, org: DidString, connection: string | undefined): Promise<void>;
  isWebhook(url: URL): boolean;
  handleWebhook(request: Request, env: Env): Promise<Response>;
  sourceFetch(env: Env, org: DidString): SourceFetch;
}
export function hostConnector<B>(def: HostDef<B>): Hosted<B>;
export const HOSTED: Record<ConnectorId, () => Promise<Hosted<unknown>>>; // lazy imports
```

- [ ] **Step 1: Write the failing tests** in `host.test.ts` with a fake `HostDef` and in-memory stubs:
  - `handleQueue` returns false for another connector's queue.
  - `start` sets the `source` setting, adds the group, enqueues `crawlStart()`, and still does so when the webhook-account refresh rejects (Task 3's test, moved here).
  - `start` with `connection: undefined` sets no setting.
  - `handleWebhook`: 405 for GET; 404 for an unknown path or an unregistered group; 400 for a non-JSON body; `unverified`'s response returned as is; a per-group path verifies and enqueues, 401 on a bad signature, 503 when verification throws; the shared path goes through `routeSharedWebhook` with Task 4's backfill.
  - `crawlGroups` refreshes each group's webhook account (errors logged) and enqueues `crawlStart()`.
- [ ] **Step 2: Run** `pnpm vitest run src/server/connectors/host.test.ts` — Expected: FAIL (module missing).
- [ ] **Step 3: Implement** `host.ts` from `slack.ts`'s current bodies.
- [ ] **Step 4: Convert each connector module** to its class exports plus one `hostConnector({...})` call, one commit each. Class names stay (`SlackConnectorGroup`, `SlackConnectorRegistry`, ...) as empty subclasses, so `wrangler.jsonc` is untouched. Existing named exports the fns import (`slackGroup`, `enqueueSlack`, `listSlackUsers`, ...) stay as one-line aliases of the hosted object until Task 10 removes their callers.
- [ ] **Step 5: Replace** `setup.ts`'s `runnerFor` with `HOSTED[id]()`, and `entry.ts`'s three chains with loops over `HOSTED` (webhook: first whose `isWebhook(url)`; queue: first whose `handleQueue` returns true, else throw as today; scheduled: `pollGroups` for all, then `crawlGroups` for all unless the short cron).
- [ ] **Step 6: Run** the app's vitest suite (346 before; expect the same plus the new tests) and the full e2e suite — Expected: PASS, 31 passed.
- [ ] **Step 7: Commit** per step 4 and 5.

### Task 10: Shared bodies for the connector server functions and pages

**Files:**
- Create: `typescript/apps/app/src/server/fns/connectorShared.ts`, `typescript/apps/app/src/components/connectors/SourceConnectorCard.tsx`
- Modify: `fns/slackConnector.ts`, `githubConnector.ts`, `driveConnector.ts`; `components/connectors/SlackConnector.tsx`, `GitHubConnector.tsx`, `DriveConnector.tsx`

**Interfaces:**
- Consumes: `Hosted` from Task 9.
- Produces:
  - `connectorView(hosted, org, { users, sharedWebhook })`: the Effect behind `getSlackConnector` and its siblings, returning `{ connected, sharedApp, webhookUrl, users, members, identities }`.
  - `linkIdentities(hosted, org, map, identitiesSet)`: the Effect behind `link*Identities`.
  - `<SourceConnectorCard source="slack" | "github" | "drive" labels={...} view={...} onLink={...} />`: renders the shared-app line or the webhook URL, and `LinkSourceUsers`.

- [ ] **Step 1: Write the failing test** for `connectorView`: `sharedApp` is true when the group's shared webhook account is set; `webhookUrl` is the per-group path otherwise; `users` is empty when not connected. Component test: with `sharedApp` it renders test id `<source>-shared-app`, otherwise `<source>-request-url` (Slack) or `<source>-webhook-url` (GitHub).
- [ ] **Step 2: Run** — Expected: FAIL (module missing).
- [ ] **Step 3: Implement,** then reduce each fn file to its `createServerFn` exports calling the shared Effects, and each component to a `SourceConnectorCard` with its labels. Test ids and visible text do not change (the e2e specs assert them).
- [ ] **Step 4: Run** the app's vitest suite and the slack, github and drive e2e specs — Expected: PASS.
- [ ] **Step 5: Commit** `app: connector pages and their server functions share one body`

### Task 11: Notion syncs promptly on a share change, in bounded steps

**Files:**
- Modify: `typescript/connectors/notion/src/handlers.ts`, `typescript/apps/app/src/server/fns/notionConnector.ts`
- Test: `typescript/connectors/notion/test/handlers.test.ts`, the fn's test

**Interfaces:**
- Produces: content bodies `{ t: "sync" }` (starts a sync), `{ t: "sync.list"; sync: string; connection: string; cursor?: string }` (one page of one member's search), `{ t: "sync.settle"; sync: string }` (groups pages by readers and writes). Reader sets found so far are kept with `remember(scope "found:<sync>:<page id>", key <member DID>)`; the first connection that returned a page is kept in setting `via:<sync>:<page id>`.

- [ ] **Step 1: Write the failing tests:**
  - `setMyNotionShared` enqueues `notionSyncStart()` when the group runs Notion, for both `shared: true` and `false`.
  - A sync over two members and three search pages each runs as `sync` → six `sync.list` → one `sync.settle`, and ends with the same spaces, records and readers as today's single-message sync (reuse the existing expectations).
  - A `sync.list` whose connection is unavailable is skipped, and `settle` still runs.
  - A second `sync` started while one is listing supersedes it: the older `sync.list` and `sync.settle` messages do nothing (compare `sync` with the `sync:current` setting).
- [ ] **Step 2: Run** `pnpm vitest run` in `connectors/notion` — Expected: FAIL.
- [ ] **Step 3: Implement.** `settle` is enqueued by the last `sync.list` to finish: `sync` records the connections outstanding in setting `sync:pending`, each connection's final `sync.list` removes itself, and the one that empties it enqueues `sync.settle`. `settle` clears the `found:` and `via:` keys of its sync with `forgetScope`.
- [ ] **Step 4: Run** the Notion suite (26 before) and the Notion e2e spec — Expected: PASS.
- [ ] **Step 5: Commit** `connector-notion: sync in bounded steps, and at once when a member shares`

### Task 12: Record the findings

**Files:**
- Modify: `docs/superpowers/plans/2026-12-16-connectors-findings.md`

- [ ] **Step 1: Add findings 134–140,** one per Part A and Part B outcome, each with what changed and what remains: pear-side webhook intake needs an app-to-pear trust path (Ruling 1); Slack Enterprise Grid org-wide installs are still not routed; Drive does not yet download binary file content through Task 5's encoding; the 5 MiB proxy cap stands.
- [ ] **Step 2: Commit** `docs: connectors simplification findings`

---

## Order and size

Part A's five tasks are independent of each other and of Part B. In Part B, 6 is independent; 7 precedes 8; 9 precedes 10; 11 is independent. Expected net change: about 900 lines removed from the connector packages and about 600 from the app, against about 500 added in the SDK and `host.ts`.

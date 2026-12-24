# Connector Clients Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Each connector is its own OAuth client at pear with only the scopes it needs, set up by an admin one at a time.

**Architecture:** The app serves one client metadata document per connector. Each connector's group object holds that connector's session for the group (`PdsSession`) instead of sending through the app's `GroupHost`. Setup is one OAuth flow per connector; the app's own group client loses all connector scopes.

**Tech Stack:** TypeScript on Cloudflare Workers (TanStack Start, Effect, Drizzle on D1, Durable Objects), `@atproto/oauth-client`, lexicon permission sets read by pear (Go), Playwright.

**Spec:** `docs/superpowers/specs/2026-12-24-connector-clients-design.md`

## Global Constraints

- Client ID: `<APP_BASE_URL>/oauth/connectors/<id>/client-metadata.json`, served for every connector in the catalog whatever `APP_CONNECTORS` says; 404 for an unknown id.
- Client name: `Habitat <name> connector`. Redirect URI: the app's `/oauth/callback`.
- Session namespace: `connector:<id>` (`DrizzleSessionStore`'s third argument).
- Permission set: `network.habitat.connector.<id>.auth`.
- No change to pear's code. No migration of existing sessions.
- Files under `typescript/connectors/` are hand-formatted at about 100 columns; app files, lexicon JSON and docs go through prettier.
- `pnpm install` drifts the lockfile: do not run it. Prefix pnpm with `npm_config_verify_deps_before_run=false`.
- Never skip or disable a test. No `time.Sleep` or real waiting in tests.

## Review Focus

- **Two admins finish two connectors' flows at once, or one admin in two tabs:** each session goes to its own connector (Task 3).
- **An admin with a narrower role authorizes a running connector again:** the previous session stays and still works (Task 3).
- **A connector's session dies:** the group stays connected to the app, other connectors run on, and no reader is removed (Task 2).
- **The callback comes back for a member who has since signed in as someone else:** nothing is stored for the group (Task 3).
- **A connector is not in `APP_CONNECTORS` but has a session:** its metadata is still served (Task 2).

---

### Task 1: What each client asks for

**Files:**

- Create: `lexicons/network/habitat/connector/{slack,github,drive,notion,gong,salesforce,reference}/auth.json`
- Modify: `typescript/apps/app/src/server/connectors/catalog.ts`
- Test: `typescript/apps/app/test/connectorCatalog.test.ts`, `internal/scope/scope_test.go`

**Interfaces:**

- Produces: `ConnectorSpec.relations?: boolean`; `ALL_CONNECTORS: readonly ConnectorSpec[]`; `connectorClientScope(spec: ConnectorSpec): string` (space-separated); `coversAll(granted: string | undefined, spec: ConnectorSpec): boolean`.

- [ ] **Step 1: Write the failing tests**

```ts
it("asks for its own set, the members and its own credential", () => {
  expect(connectorClientScope(connectorSpec("slack")).split(" ")).toEqual([
    "atproto",
    "include:network.habitat.connector.slack.auth",
    "space:org.atgrp.members?authority=*&action=read",
    "space:network.habitat.metadata?authority=*&action=read",
    "credential:slack.com?action=proxy&action=verify",
  ]);
});
```

`github`, `drive`, `notion` and `gong` also have, before the credential, `rpc:network.habitat.relationship.<m>?aud=*` for `listRelations`, `setUserRelation`, `setSpaceRelation`, `deleteRelation`; `slack`, `salesforce` and `reference` have none.

`coversAll`, for Slack: true for exactly what was asked; true when the credential scope gained `&connection=c1`; false without the `include:` entry; false with only `action=proxy`; false for `undefined`.

For each connector, that its `auth.json`:

- names exactly the connector's space types, each with `authority: "*"`, the collections its space holds, `action: ["read", "create", "update", "delete"]` and `manage: ["create", "update", "delete"]`. For slack, notion, gong, salesforce and reference, compare with the space lexicons in `lexicons/network/habitat/connector/<id>/`. GitHub and Drive publish no lexicons yet, so for them the test holds the list: `github.{repo,team,identities}` and `drive.{drive,folder,file,group,identities}`, with the collections `authGroup.json` gives them today;
- names nothing outside `network.habitat.connector.<id>.`.

Go, `TestScopeConnectorSetsStayInTheirNamespace`: for each of the seven ids, `Granted([]string{"include:network.habitat.connector.<id>.auth"}, group)` is not empty and every scope in it is a `Space` whose `Type` starts with `network.habitat.connector.<id>.`.

- [ ] **Step 2: Run them.** `npx vitest run test/connectorCatalog.test.ts` in `typescript/apps/app`; `go test ./internal/scope`. Expected: FAIL, no such export; empty sets.
- [ ] **Step 3: Write the seven sets.** Move each connector's entries over from `lexicons/network/habitat/authGroup.json`, adding `read`. Leave `authGroup.json` as it is until Task 3. Title `Habitat <name> connector`, detail `Mirror <name> into the group, with <name>'s own access.` Regenerate `typescript/api/src/generated` the way the repository does. `authMember.json`, by which members read mirrored records, stays as it is.
- [ ] **Step 4: Write the catalog functions.** `coversAll` compares every non-credential scope as a string and uses `covers` for the credential.
- [ ] **Step 5: Run the tests again.** Expected: PASS. Also `go test ./...` for the packages that read `lexicons/`.
- [ ] **Step 6: Commit.** `connectors: a permission set for each connector`

### Task 2: A client and a session for each connector

**Files:**

- Modify: `typescript/internal/src/oauthClient/client.ts` (`clientMetadata` takes `path?: string`, default `CLIENT_METADATA_PATH`)
- Modify: `typescript/apps/app/src/server/oauth.ts`, `src/server/hosts/pdsSession.ts`, `src/server/hosts/{groupHost,userHost}.ts`, `src/server/connectors/host.ts`, and the group classes in `src/server/connectors/{slack,github,drive,notion,gong,salesforce,reference}.ts`
- Create: `typescript/apps/app/src/routes/oauth.connectors.$id.client-metadata[.]json.ts`
- Test: `test/connectorClients.test.ts` (new), `test/hosts.test.ts`, `test/connectorHost.test.ts`, `test/fakeOAuth.ts`

**Interfaces:**

- Consumes: `connectorClientScope`, `ALL_CONNECTORS`.
- Produces:
  - `connectorClientMetadata(env: ConnectorEnv, id: ConnectorId): OAuthClientMetadataInput`
  - `createConnectorOAuthClient(env: Env, id: ConnectorId): OAuthClient`
  - `connectorSessions(env: Env, id: ConnectorId): DrizzleSessionStore`
  - `new PdsSession(env, did, onForget, connector?: ConnectorId)`
  - `connectorPearFetch(env: Env, id: ConnectorId, did: string): FetchHandler`, which keeps one `PdsSession` for as long as it lives; group classes build it once.

- [ ] **Step 1: Write the failing tests**
  - Metadata for `gong`: `client_id` is `https://app.test/oauth/connectors/gong/client-metadata.json`, `client_name` `Habitat Gong connector`, `redirect_uris` only `https://app.test/oauth/callback`, `scope` equal to `connectorClientScope`. The route answers 200 for a connector missing from `APP_CONNECTORS` and 404 for `nope`.
  - A Slack group object's call is sent with the session stored under `connector:slack`, and not the group's own, with both stored for the same DID.
  - With only the group's own session stored, that call answers 401 `SessionUnavailable`.
  - After a connector's session fails to restore: its row is gone, the group's own session row and `isConnectedOrg` are unchanged, and another connector's row is unchanged.
- [ ] **Step 2: Run them.** Expected: FAIL.
- [ ] **Step 3: Implement.** `PdsSession` with a `connector` builds that connector's client and forgets from its namespace; `onForget` does nothing for connectors. Replace `groupPearFetch` in all seven group classes and delete it.
- [ ] **Step 4: Run** the app's whole suite and `npx tsc --noEmit`. Expected: PASS; tsc shows only the known error in `docs.$docId.tsx`.
- [ ] **Step 5: Commit.** `app: each connector has its own client and session`

### Task 3: Set up one connector at a time

**Files:**

- Modify: `typescript/apps/app/src/server/oauth.ts`, `src/server/fns/auth.ts`, `src/server/connectors/setup.ts`, `src/server/connectors/host.ts`, `src/server/connectors/catalog.ts`, `src/server/effect/services.ts`, `src/routes/_member/g.$org/connectors.tsx`, `lexicons/network/habitat/authGroup.json`
- Create: `src/components/connectors/ConnectorSetup.tsx`; delete `AuthorizeConnectors.tsx`
- Test: `test/connectorSetup.test.ts` (new), `test/connectorCatalog.test.ts`, `internal/scope/scope_test.go`

**Interfaces:**

- Consumes: Task 2's client and session functions, `coversAll`.
- Produces:
  - `OAuthAppState` gains `{ kind: "connector"; connector: ConnectorId; orgDid: string; memberDid: DidString }`; `org` loses `returnTo`.
  - `startConnectorSetup({ org, connector }): { redirectUrl }`, for members who `can.configureConnectors`, for connectors in `APP_CONNECTORS` only.
  - `ConnectorStatus = "running" | "noConnection" | "notSetUp"`.
  - `ConnectorsNotice = { connector?: ConnectorId; problem?: "kept" | "notGranted" | "noConnection" }`.
  - `Hosted.usable(env, org)`: `listUsable` asked with the connector's own session.

- [ ] **Step 1: Write the failing tests** (fake OAuth client, D1 as in `oauthStores.test.ts`)
  - A member without `configureConnectors` cannot start a setup; nor can an admin for a connector that is not enabled.
  - The request asks for `connectorClientScope(spec)` with the connector's client ID and carries the member as `login_hint`.
  - Callback, everything granted, one usable connection: that connector starts with it, no other connector's `start` is called, and the page opens with no notice.
  - Callback, credential missing, no previous session: nothing starts, the new session is deleted, notice `notGranted`.
  - Callback, set narrowed, previous session covers: the previous session is back, the connector still runs, notice `kept`.
  - Callback, no connection picked: notice `noConnection`, state `noConnection`. Notion and Salesforce run without one.
  - Two pending setups (Slack, Gong) completed in the reverse order: each session is stored under its own connector.
  - Callback while signed in as another member: goes to `/login` and leaves the group's previous connector session as it was. The same when the DID that comes back is not the group's, which is refused as for a group connect.
  - The connection a running connector uses is kept while still usable.
  - `clientScope` and `scopeFor("org", env)` contain no `credential:` and no `network.habitat.connector`, whatever `APP_CONNECTORS` is.
  - Go: `include:network.habitat.authGroup` grants nothing under `network.habitat.connector`.
- [ ] **Step 2: Run them.** Expected: FAIL.
- [ ] **Step 3: Implement the flow.** The callback reads the pending state first, as `previousGroupSession` does now, to choose the client and read the previous session. Do every check on who is signed in before a new session replaces the old, or put the old one back. Remove `settleGroupSession`, `startConnectors` for all, `keepPrevious`, `groupScope` and `connectorScopes`, and the connector entries and `network.habitat.metadata` from `authGroup.json` if nothing in the app reads emails as the group.
- [ ] **Step 4: Implement the page.** `ConnectorSetup` shows, for each connector, its name, state and button as in the spec's table, above its existing section. `data-testid="connector-<id>"` stays, and the button's accessible name is `Set up <name>` or `Authorize <name> again`. Texts: `kept`: "Your roles don't let you grant everything <name> needs, so Habitat kept its existing authorization. Ask an admin who can to authorize it."; `notGranted`: "<name> isn't running: your roles don't let you grant everything it needs. Ask an admin who can to set it up."; `noConnection`: "<name> isn't running: no connection was picked for it. Set it up again and connect it."
- [ ] **Step 5: Run** the app's suite, tsc, `go test ./internal/scope ./internal/oauthserver ./internal/atgrp`, `golangci-lint run ./...`. Expected: PASS.
- [ ] **Step 6: Commit.** `app: an admin sets up one connector at a time`

### Task 4: End to end, and the documents

**Files:**

- Modify: `e2e/harness/pages/chalkApp.ts` (`authorizeConnectors` becomes `setUpConnector(name, admin, atConsent)`), all seven connector specs in `e2e/tests/`
- Modify: `docs/superpowers/specs/2026-12-15-external-connectors-design.md` and the operator steps of the Slack, GitHub, Drive, Notion, Gong and Salesforce designs; `docs/superpowers/plans/2026-12-16-connectors-findings.md`

- [ ] **Step 1: Change the harness and specs.** Every spec sets up only its own connector. Consent shows the client's name and exactly one provider.
- [ ] **Step 2: Add to `connectors.spec.ts`:** an org with the reference connector running sets up Slack; the reference chat still mirrors a message posted afterwards. A request with the app's own group session to `network.habitat.credential.proxy` for the reference connection is refused.
- [ ] **Step 3: Run** every e2e spec on fresh images. Expected: PASS.
- [ ] **Step 4: Correct the documents.** What is no longer true: one session for all; "listing a connector while pear lacks its provider stops all groups from authorizing" (now only that connector's setup fails); authorizing all connectors again when one is added.
- [ ] **Step 5: Commit.** `docs, e2e: a client for each connector`

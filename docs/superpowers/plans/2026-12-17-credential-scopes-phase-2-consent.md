# Credential Scopes Phase 2: Consent Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An app can request `credential:` scopes when signing in to an org; the consent screen shows them, lets the member narrow to specific connections, and connects a missing credential in place.

**Architecture:** `internal/oauthserver` validates requested credential scopes at PAR, splits role-narrowed scopes into granted and withheld, builds one consent entry per requested provider from the credential store, and rewrites the granted credential scopes from the member's choices before issuing the session. Two new browser routes connect a credential during consent (form or provider redirect) using the store's existing connect functions. pear-pages renders a "Connected accounts" section. Nothing is written to the credential store's grant table.

**Tech Stack:** Go, fosite, Inertia (`internal/webui`), React + vitest (`typescript/apps/pear-pages`), testify `require`.

**Spec:** `docs/superpowers/specs/2026-12-17-credential-scopes-design.md` (sections "Authorization flow", "Connecting during consent", "Consent screen"). Requires phase 1's plan (`2026-12-17-credential-scopes-phase-1-grammar-and-roles.md`) to be merged.

## Global Constraints

- An app's request may not carry provider `*`, `action=manage`, a `connection`, or a provider that is not `Registry.Requestable`; such a request fails with OAuth error `invalid_scope`.
- Personal (non-org) sessions: credential scopes are dropped, silently, before consent.
- Entry states, exactly: `ready`, `needsSetup`, `needsManager`, `unavailable`.
- Grant rule on approval, per provider: every listed connection ticked → the scope as requested (no `connection`); a subset → the scope with those `connection` IDs; none → the scope is left out. `needsManager`, `unavailable`, and a skipped `needsSetup` are left out and sign-in continues.
- Connections made during consent are org connections (`Member ""`), actor = the signing member, only when the member holds `manage` for the provider.
- A redirect provider uses the org's existing integration for the provider, else a preset; with neither, the entry is `needsManager` with note `Set this provider up in settings first.`
- Secret form values are never sent back to the browser.
- No rows are written to the credential store's grant table.
- The two new routes keep the consent request binding (`pageRequest`, `consentProof`) and CSRF protection that `POST /oauth/consent` has.
- Go rules in `.claude/rules/go-conventions.md`, `.claude/rules/go-tests.md`; TypeScript rules in `.claude/rules/ts-frontend.md`; `golangci-lint run ./...` 0 issues; `.testcoverage.yml` thresholds; `moon run pear-pages:lint-check` and `:format-check` clean.
- After any `moon` command, revert its rewrites of `go.mod`, `go.sum`, `go.work.sum`, `cmd/pear/go.mod`, `cmd/pear/go.sum`.

## Review Focus

- A member who posts a connection ID that was not in their consent entry (another org's, another provider's, one their role policy excludes) must be refused, not granted.
- A member without `manage` who posts to the connect route directly must be refused.
- A credential callback arriving in a different browser session than the one that started it must not complete the connection.
- An app whose only grantable scopes are credentials the org has not set up must still fail cleanly (the existing "your roles grant none of the requested access" path) rather than issue an empty session.
- Re-consent after a connection was disconnected: a scope narrowed to that ID must simply list what exists now.

---

### Task 1: Validate requested credential scopes

**Files:**
- Create: `internal/oauthserver/credential_scopes.go`, `credential_scopes_test.go`
- Modify: `internal/oauthserver/oauth_server.go` (`HandlePAR`, and the non-PAR authorize entry if one accepts scopes), the server's constructor/options, `internal/pear/services/services.go`, `internal/pear/handlers/testutil`

**Interfaces:**
- Consumes: phase 1 `scope.Parse`, `scope.Credential.Requestable`, `credentials.Registry.Requestable`.
- Produces:
  ```go
  // CredentialProviders answers which providers an app may request.
  type CredentialProviders interface {
      Requestable(id credentials.ProviderID) bool
  }
  // validateCredentialScopes returns an error naming the first requested
  // credential scope an app may not ask for.
  func validateCredentialScopes(providers CredentialProviders, requested []string) error
  ```
  The server takes the registry through a new option; without it every credential scope is invalid.

- [ ] **Step 1: Write the failing tests**: `TestValidateCredentialScopes` — table: `credential:openai.com?action=proxy` ok; `credential:*`, `credential:openai.com?action=manage`, `credential:openai.com?connection=c1`, `credential:nosuch.example`, `credential:mcp` → error; non-credential scopes ignored. `TestPARRejectsUnrequestableCredentialScope` (use `newBrowserFixture`/`f.par`): response is 400 with `error: invalid_scope`.
- [ ] **Step 2: Run** `go test ./internal/oauthserver/` — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** — `oauthserver: validate requested credential scopes`

### Task 2: Granted and withheld scopes

**Files:**
- Modify: `internal/oauthserver/group_login.go` (`grantableScopes`), its callers `browser.go:consentPage`, `oauth_server.go:finishAuthorize`
- Test: `internal/oauthserver/group_login_test.go`

**Interfaces:**
- Produces:
  ```go
  type grantable struct {
      Granted  []string // what the session may carry
      Withheld []string // requested credential scopes the authorizer's roles do not allow at all
  }
  func (o *OAuthServer) grantableScopes(ctx context.Context, subject, authorizer syntax.DID, requested []string) (grantable, *web.Response)
  ```
  - Org subject: `Granted` is `AuthorizeGroupScopes`' result. A requested credential scope goes to `Withheld` when no granted scope has its provider.
  - Personal subject: `Granted` is `requested` without credential scopes; `Withheld` is empty.
  - The existing 401 when an org session's `Granted` is empty stays.

- [ ] **Step 1: Write the failing tests**: `TestGrantableScopesWithholdsCredentials` (`fakeGroups{held}` holding only the rpc scope: granted has the rpc, withheld has `credential:adp.com`); `TestGrantableScopesKeepsRoleNarrowedCredential` (held `credential:adp.com?action=proxy`, requested proxy+token → granted `credential:adp.com?action=proxy`, withheld empty); `TestGrantableScopesDropsCredentialsForPersonalSessions`.
- [ ] **Step 2–4: Run (FAIL), implement, run** `go test ./internal/oauthserver/` (PASS).
- [ ] **Step 5: Commit** — `oauthserver: report withheld credential scopes`

### Task 3: Credential store helpers for consent

**Files:**
- Create: `internal/credentials/consent.go`, `consent_test.go`

**Interfaces:**
- Produces:
  ```go
  type ConnectKind string
  const (
      ConnectForm     ConnectKind = "form"
      ConnectRedirect ConnectKind = "redirect"
  )
  // ConnectOption says how an org connection of provider can be made now.
  type ConnectOption struct {
      Kind        ConnectKind
      Fields      []Field       // ConnectForm only
      Integration IntegrationID // ConnectRedirect: the org's integration; empty when a preset serves
      Preset      PresetID      // ConnectRedirect with a preset
  }
  // ErrNoIntegration: a redirect provider with no org integration and no preset.
  var ErrNoIntegration = errors.New("credentials: provider has no integration for this org")
  func (s *Store) ConnectOption(ctx context.Context, org syntax.DID, provider ProviderID) (ConnectOption, error)
  // Supports reports whether provider can serve action (token needs
  // TokenExporter, verify needs WebhookVerifier, proxy always).
  func (s *Store) Supports(provider ProviderID, action Action) bool
  ```
  `ConnectOption` returns `ErrNotFound` for an unregistered provider. A provider implementing both connectors is `ConnectRedirect`. When several org integrations exist for the provider, the earliest created is used.

- [ ] **Step 1: Write the failing tests** with `credtest` fakes: `TestConnectOptionForm` (fields match `Fields()`), `TestConnectOptionRedirectUsesOrgIntegration`, `TestConnectOptionRedirectFallsBackToPreset`, `TestConnectOptionRedirectWithoutIntegration` (`ErrNoIntegration`), `TestConnectOptionUnknownProvider`, `TestStoreSupports`.
- [ ] **Step 2–4: Run (FAIL), implement, run** `go test ./internal/credentials/...` (PASS).
- [ ] **Step 5: Commit** — `credentials: connect options for consent`

### Task 4: Consent entries and narrowing

**Files:**
- Create: `internal/oauthserver/credential_consent.go`, `credential_consent_test.go`
- Modify: `browser.go` (`consentPage`, `requestForm`), `oauth_server.go` (`consent`, `finishAuthorize`), `group_login.go` (`Groups` interface), server options, `services.go`, test fixtures (`fakeGroups`)

**Interfaces:**
- Consumes: Task 2 `grantable`; Task 3 `ConnectOption`, `Supports`; phase 1 `atgrp.Store.AllowsCredential`.
- Produces:
  ```go
  // Credentials is what consent needs from the credential store.
  type Credentials interface {
      ListConnections(ctx context.Context, org, member syntax.DID) ([]credentials.Connection, error)
      ConnectOption(ctx context.Context, org syntax.DID, provider credentials.ProviderID) (credentials.ConnectOption, error)
      Supports(provider credentials.ProviderID, action credentials.Action) bool
      ConnectWithForm(ctx context.Context, in credentials.ConnectInput, values map[string]string) (credentials.Connection, error)
      StartConnection(ctx context.Context, in credentials.ConnectInput, redirectURI string) (string, error)
      CompleteConnection(ctx context.Context, caller syntax.DID, state string, callback url.Values) (credentials.Connection, error)
  }
  // Groups gains:
  AllowsCredential(ctx context.Context, group, actor syntax.DID, provider, connection string, action scope.CredentialAction) (bool, error)

  type credentialEntry struct {
      Scope       string                 `json:"scope"`    // as requested
      Provider    string                 `json:"provider"`
      Actions     []string               `json:"actions"`  // grantable actions
      State       string                 `json:"state"`
      Note        string                 `json:"note,omitempty"`
      Connections []credentialConnection `json:"connections"` // never nil
      Connect     *credentialConnect     `json:"connect,omitempty"`
  }
  type credentialConnection struct { ID, Name string } // json id, name
  type credentialConnect struct {
      Kind   string            `json:"kind"`
      Fields []credentialField `json:"fields,omitempty"` // name, label, secret, optional
  }
  func (o *OAuthServer) credentialEntries(ctx context.Context, org, authorizer syntax.DID, g grantable) ([]credentialEntry, error)
  // narrowCredentials rewrites granted's credential scopes from the member's
  // choices (provider → connection IDs; absent provider = untouched).
  func narrowCredentials(granted []string, entries []credentialEntry, chosen map[string][]string) ([]string, error)
  var errUnknownConnection = errors.New("oauthserver: connection not offered")
  ```
- Rules:
  - One entry per requested provider, sorted by provider. `Withheld` scopes → `unavailable`, no connections.
  - For a granted scope: `Connections` = active org connections with that provider, for which the scope allows at least one action (so a role policy's `connection` narrowing shows only those), and whose provider `Supports` every granted action; an action the provider does not support is removed from `Actions` and from the granted scope. Non-empty → `ready`.
  - Empty: `Groups.AllowsCredential(org, authorizer, provider, "", manage)` true and `ConnectOption` succeeds → `needsSetup` with `Connect`; `ErrNoIntegration` → `needsManager` with the note from Global Constraints; no manage → `needsManager`.
  - `consentPage` adds prop `credentials` (always an array).
  - `requestForm` gains `Credentials map[string][]string` (`json:"credentials"`). `finishAuthorize` recomputes entries, applies `narrowCredentials`, and grants the result. An ID not in the entry → `errUnknownConnection` → 400. Entries that are not `ready` are removed from the granted set. If nothing at all remains granted, the existing 401 applies.
  - A scope already narrowed by role policy to `c1,c2` with both ticked stays `connection=c1&connection=c2` (never widened).

- [ ] **Step 1: Write the failing tests** (a `fakeCredentials` in the test file implementing `Credentials`):
  - `TestCredentialEntriesStates`: one provider in each of the four states, plus the no-integration note.
  - `TestCredentialEntriesHonoursRolePolicyConnections`: granted `credential:adp.com?connection=c1`, org has `c1` and `c2` → only `c1` listed.
  - `TestCredentialEntriesDropsUnsupportedAction`: provider without token export, requested proxy+token → `Actions ["proxy"]`.
  - `TestNarrowCredentials`: table — all ticked → unchanged; subset `[c1]` of `[c1,c2]` → `credential:x.com?action=proxy&connection=c1`; `[]` → removed; unknown ID → `errUnknownConnection`; provider absent from `chosen` → unchanged; role-narrowed scope with all ticked → unchanged.
  - `TestConsentPagePropsIncludeCredentials` (extend `TestConsentPageProps`' fixture).
  - `TestConsentGrantsNarrowedCredentialScope`: drive PAR → consent POST with `credentials: {"openai.com": ["c1"]}` → exchange; token response `scope` contains `credential:openai.com?action=proxy&connection=c1`.
  - `TestConsentRejectsUnofferedConnection`: POST with another org's connection ID → 400, no code issued.
  - `TestConsentSkipsCredentialsNotSetUp`: org with none, member without manage → sign-in succeeds, token scope has no credential scope.
  - `TestConsentWritesNoGrantRows`: after the narrowed-grant flow, the credential store's `ListGrants` for `c1` is empty (use a real `credentials.Store` here, as `internal/llmgateway/store_test.go` builds one).
- [ ] **Step 2–4: Run (FAIL), implement, run** `go test ./internal/oauthserver/ ./internal/pear/...` (PASS).
- [ ] **Step 5: Commit** — `oauthserver: credential entries on consent`

### Task 5: Connect during consent

**Files:**
- Create: `internal/oauthserver/credential_connect.go`, `credential_connect_test.go`
- Modify: `browser.go` (`BrowserRoutes`), `flows.go`

**Interfaces:**
- Consumes: Task 4 `Credentials`, `credentialEntries`.
- Produces:
  - `POST /oauth/consent/credential`, body `{request, provider, values?: {name: value}}`.
  - `GET /oauth/credential-callback` (provider redirect target; `state` plus the provider's parameters).
  - `flows` gains `saveCredentialState(ctx, sessionID, requestKey, state string) error` and `credentialState(ctx, sessionID, state string) (requestKey string, ok bool)`, same TTL as proofs.
- Rules:
  - Both routes run `pageRequest` and `consentProof` as `consent` does. The POST then requires the provider's entry (from `credentialEntries`) to be `needsSetup`, or `ready` with manage held (adding another connection); otherwise 403.
  - Connection name: the provider ID; on `credentials.ErrNameTaken`, retry with `-2`, `-3`, … up to `-9`, then fail.
  - Form: `ConnectWithForm(ConnectInput{Org, Provider, Name, Actor: authorizer}, values)`; a provider validation error re-renders consent with prop `credentialError: {provider, message}` and never echoes `values`; success redirects to `consentPath` for the same request.
  - Redirect: `StartConnection(…, "<issuer>/oauth/credential-callback")`; save the returned URL's `state` with `saveCredentialState`; respond with an Inertia external redirect (the repo's existing helper for leaving the app, as the PDS sign-in redirect uses).
  - Callback: look up `credentialState` by the browser session; unknown → 400. `CompleteConnection(ctx, authorizer, state, query)`; on error redirect to consent with `credentialError`; on success redirect to consent. If the consent request has expired, render the existing expired-request error; the connection is kept.

- [ ] **Step 1: Write the failing tests** (`fakeCredentials` records calls):
  - `TestCredentialConnectForm`: manager posts values → `ConnectWithForm` called with `Member ""`, `Actor` = member, provider and name `openai.com`; next consent page lists the connection.
  - `TestCredentialConnectFormError`: fake returns a validation error → page has `credentialError`, and the response body does not contain the submitted secret.
  - `TestCredentialConnectRequiresManage`: member without manage → 403, no store call.
  - `TestCredentialConnectRequiresConsentInProgress`: a session that does not own the request → the same refusal `POST /oauth/consent` gives.
  - `TestCredentialConnectNameCollision`: fake returns `ErrNameTaken` once → second call uses `openai.com-2`.
  - `TestCredentialConnectRedirectRoundTrip`: POST → redirect to the fake's URL; callback with the state → `CompleteConnection` called with caller = member → redirect to consent.
  - `TestCredentialCallbackFromOtherSession`: same state, different browser session → 400, `CompleteConnection` not called.
  - `TestCredentialConnectCSRF`: POST without the CSRF token is refused (pattern: `TestBrowserCSRFSkipsOnlyAuthorize`).
- [ ] **Step 2–4: Run (FAIL), implement, run** `go test ./internal/oauthserver/ ./internal/pear/...`, `golangci-lint run ./...` (PASS, 0 issues).
- [ ] **Step 5: Commit** — `oauthserver: connect a credential during consent`

### Task 6: Consent screen

**Files:**
- Create: `typescript/apps/pear-pages/src/components/credentials.ts`, `credentials.test.ts`, `src/components/CredentialSection.tsx`, `CredentialSection.test.tsx`
- Modify: `src/pages/login/consent.tsx`, `consent.test.tsx`, `src/components/scopes.ts` (`sectionsFor` skips `credential` descriptions so they are not shown twice)

**Interfaces:**
- Consumes: props `credentials: CredentialEntry[]` and optional `credentialError: {provider, message}` from Tasks 4–5.
- Produces:
  ```ts
  export type CredentialEntry = {
    scope: string; provider: string; actions: string[];
    state: "ready" | "needsSetup" | "needsManager" | "unavailable";
    note?: string;
    connections: { id: string; name: string }[];
    connect?: { kind: "form" | "redirect"; fields?: { name: string; label: string; secret: boolean; optional: boolean }[] };
  };
  // Only providers whose ticked set is a strict subset, or empty.
  export function chosenConnections(entries: CredentialEntry[], ticked: Record<string, string[]>): Record<string, string[]>;
  export function actionSummary(actions: string[]): string;
  ```
- Copy, exactly: section heading `Connected accounts`; action lines `make requests as the org's account` (proxy), `read an access token` (token), `verify webhooks` (verify), joined with `, `; `needsSetup` text `Not set up yet.` with button `Connect`; `needsManager` text `Not set up yet. Ask someone who manages {provider}.` (or the entry's `note` when present) with a `Not granted` tag; `unavailable` text `Your roles can't grant this.` with a `Not granted` tag.
- Behaviour: `ready` with one connection shows its name, no checkbox; with several, a checkbox each, all ticked. The consent form posts `{request, credentials: chosenConnections(…)}`. The connect form posts `{request, provider, values}` to `/oauth/consent/credential`; secret fields are `type="password"`; a redirect provider shows only the `Connect` button. `credentialError` shows its message under that provider.

- [ ] **Step 1: Write the failing tests**: `credentials.test.ts` — `chosenConnections` (all ticked → `{}`; subset → that provider only; none ticked → `{provider: []}`), `actionSummary`. `CredentialSection.test.tsx` — one render per state asserting the copy above; several connections render checkboxes all checked; connect form posts provider and values; secret field is a password input. `consent.test.tsx` — submitting with one of two connections unticked posts `credentials: {"openai.com": ["c1"]}`; with nothing changed posts `credentials: {}`; no section when `credentials` is empty.
- [ ] **Step 2: Run** `pnpm --filter pear-pages test` — FAIL. **Step 3: Implement.**
- [ ] **Step 4: Run** `pnpm --filter pear-pages test`, `moon run pear-pages:lint-check`, `moon run pear-pages:format-check`, `moon run pear-pages:build` — PASS. Commit the build output only if `git status` shows tracked files under `internal/webui/public` changed.
- [ ] **Step 5: Run the Go gate** — `go test ./... -coverprofile=coverage.out && go-test-coverage --config .testcoverage.yml --profile coverage.out` — PASS. Do not commit `coverage.out`.
- [ ] **Step 6: Commit** — `pear-pages: connected accounts on the consent screen`

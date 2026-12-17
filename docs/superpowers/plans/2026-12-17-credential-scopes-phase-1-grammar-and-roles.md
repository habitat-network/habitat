# Credential Scopes Phase 1: Grammar and Role Policies Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Pear understands `credential:` scopes and knows, per role, which credential permissions a member holds; nothing requests or uses them yet.

**Architecture:** `internal/scope` gains a comparable `Credential` scope value (one provider, one action, one connection selector per value, like `Space` has one action per value). Role credential permissions live in a new `network.habitat.credential.rolePolicy` record beside each `org.atgrp.role` record and are folded into `atgrp.Access.Permissions` when roles are loaded, so the existing consent-time and request-time intersections cover credentials. Provider IDs for single-service providers become their domains.

**Tech Stack:** Go, indigo `atproto/auth` (`ParseGenericScope`), GORM, lexgen (`moon run go/api:generate`, `moon run typescript/api:generate`), testify `require`.

**Spec:** `docs/superpowers/specs/2026-12-17-credential-scopes-design.md` (sections "Scope grammar", "Role policy record", rollout phase 1).

## Global Constraints

- Grammar: `credential:<domain>?action=<action>[&action=…][&connection=<id>[&connection=…]]`. Actions `proxy`, `token`, `verify`, `manage`. No `action` means `proxy`. No `connection` means all.
- `*` as the domain, `action=manage`, and `connection` are valid in role policies; an app's request may carry none of them (enforced in phase 2; phase 1 only provides the predicate).
- `internal/scope` holds no provider list and no global state: any non-empty domain parses. Whether a domain is a registered provider is checked where the registry is at hand (the role-policy methods here, PAR in phase 2).
- Scope values are used as map keys (`scope.Intersect`), so `Credential` must be comparable: no slices or maps in it.
- Provider IDs: `openai` → `openai.com`, `anthropic` → `anthropic.com`, `google` → `google.com`. `mcp`, `generic-api-key`, `ollama` keep their IDs. No data migration. `network.habitat.llm.*` provider values (`openai`, …) and the `llm_connections.provider` column do not change.
- Admin role default policy, exactly: `credential:*?action=proxy&action=token&action=verify&action=manage`. Member role: none.
- The role policy record is written only by pear as the group; raw record writes to its collection are refused.
- Go rules in `.claude/rules/go-conventions.md` and `.claude/rules/go-tests.md` (`require`, fakes not mocks, no `time.Sleep`, `TestComponentWhatItTests`); `golangci-lint run ./...` 0 issues; `.testcoverage.yml` thresholds (file ≥60%, package ≥70%) — tests live in the package they cover.
- After any `moon` command, revert its rewrites of `go.mod`, `go.sum`, `go.work.sum`, `cmd/pear/go.mod`, `cmd/pear/go.sum` unless the task changed dependencies.

## Review Focus

- A role policy naming specific connections must narrow what a member can grant to those connections, not widen it to all.
- A member with two roles gets the union of both roles' credential permissions.
- A `credential:` string in a token or role record that fails to parse must be ignored, not treated as allowing anything, and must not break parsing of the scopes beside it.
- `Format` must round-trip: scopes parsed from a string, formatted, and parsed again are the same set (otherwise consent narrowing silently drops or widens credentials).
- A policy record left behind for a deleted role must grant nothing.

---

### Task 1: Provider IDs become domains

**Files:**
- Modify: `internal/credentials/providers/openai/provider.go`, `…/anthropic/provider.go`, `…/google/provider.go` (the `ID` consts)
- Modify: `internal/llmgateway/store.go` (`credentialProvider`)
- Test: `internal/llmgateway/store_test.go`, the three `provider_test.go` files

**Interfaces:**
- Produces: `openai.ID == "openai.com"`, `anthropic.ID == "anthropic.com"`, `google.ID == "google.com"`. `llmgateway.credentialProvider(p Provider) credentials.ProviderID` maps `ProviderOpenAI`→`openai.ID`, `ProviderAnthropic`→`anthropic.ID`, `ProviderGoogle`→`google.ID`, `ProviderOllama`→`ollama.ID` (a switch; unknown returns `""`).

- [ ] **Step 1: Write the failing test** — `TestStoreCredentialProviderUsesDomainIDs` in `internal/llmgateway/store_test.go`: add an OpenAI connection, then assert the credential connection's `Provider` is `"openai.com"` while `ListConnections` (the llm one) still reports provider `"openai"`. Update each provider's ID assertion.
- [ ] **Step 2: Run** `go test ./internal/llmgateway/ ./internal/credentials/...` — FAIL on the new assertions.
- [ ] **Step 3: Change the consts and `credentialProvider`.** Leave `mcpgateway` preset IDs (`AppGoogle = "google"`) alone: they are preset IDs, not provider IDs.
- [ ] **Step 4: Run** `go test ./internal/... ./cmd/pear/...` — PASS (both legacy moves included).
- [ ] **Step 5: Commit** — `credentials: provider IDs are their domains`

### Task 2: `scope.Credential`

**Files:**
- Create: `internal/scope/credential.go`, `internal/scope/credential_test.go`
- Modify: `internal/scope/scope.go` (`Covers`, `intersect`), `parse.go` (`parse`, `expand`), `format.go`, `set.go`, `describe.go`
- Test: `internal/scope/scope_test.go`, `describe_test.go`

**Interfaces:**
- Produces:
  ```go
  type CredentialAction string
  const (
      CredentialProxy  CredentialAction = "proxy"
      CredentialToken  CredentialAction = "token"
      CredentialVerify CredentialAction = "verify"
      CredentialManage CredentialAction = "manage"
  )
  // One provider, one action, one connection selector per value.
  type Credential struct {
      Provider   Selector // a provider ID (domain), or Any
      Action     CredentialAction
      Connection Selector // a connection ID, or Any
  }
  func (Credential) isScope()
  // Requestable reports whether an app may ask for c: a named provider,
  // not manage, every connection.
  func (c Credential) Requestable() bool
  func (s Set) AllowsCredential(provider, connection string, action CredentialAction) bool
  ```
  `Description` gains `Credential *CredentialDescription` (`json:"credential,omitempty"`) with `Provider string; Actions []string; Connections []string` (json `provider`, `actions`, `connections`); for a credential scope `Resource` is `"credential"` and `Title` is the provider.
- `Parse("credential:…")` returns the product of the string's actions and connections as `Credential` values (connection `Any` when none named). Malformed (returns `ErrMalformed`): empty domain, unknown action, empty `connection` value, any other query parameter.
- `Covers(granted, wanted)`: provider `Any` or equal; action equal; connection `Any` or equal. `intersect`: `meet` on provider and on connection, actions must be equal.
- `Format`: per provider, group values by connection into action lists, merge connections whose action lists are identical, emit one string per group with actions in the order proxy, token, verify, manage and connections sorted; `Any` connection emits no `connection` parameter and absorbs named ones with the same actions.
- `permissionSets` entries (`expand`) accept resource `credential` the same way.

- [ ] **Step 1: Write the failing tests** in `credential_test.go`:
  - `TestScopeParseCredential`: table —
    `credential:github.com` → `{github.com, proxy, *}`;
    `credential:github.com?action=proxy&action=token` → two values;
    `credential:github.com?action=proxy&connection=c1&connection=c2` → two values;
    `credential:*?action=manage` → `{*, manage, *}`;
    `credential:`, `credential:github.com?action=write`, `credential:github.com?connection=`, `credential:github.com?foo=1` → `ErrMalformed`.
  - `TestScopeCredentialCovers`: `{*,proxy,*}` covers `{github.com,proxy,c1}`; `{github.com,proxy,c1}` does not cover `{github.com,proxy,*}` nor `{github.com,token,c1}` nor `{slack.com,proxy,c1}`; a `Credential` never covers an `RPC` or `Space` and vice versa.
  - `TestScopeCredentialIntersect`: `[{github.com,proxy,*},{github.com,token,*}]` ∩ `[{*,proxy,c1}]` = `[{github.com,proxy,c1}]`.
  - `TestScopeFormatCredentialRoundTrips`: for each of `credential:github.com`, `credential:github.com?action=proxy&action=token`, `credential:github.com?action=proxy&connection=c1&connection=c2`, `credential:*?action=proxy&action=token&action=verify&action=manage`, and the mixed set `{github.com,proxy,c1},{github.com,proxy,c2},{github.com,token,c1}`: `Parse(Format(Parse(x)))` equals `Parse(x)` as a set.
  - `TestScopeSetAllowsCredential`: a set from `credential:github.com?connection=c1` allows `("github.com","c1",proxy)`, not `c2`, not `token`; `All()` allows `("anything.example","c9",manage)`.
  - `TestScopeCredentialRequestable`: false for provider `*`, for `manage`, for a named connection; true for `{github.com, token, *}`.
  - `TestScopeGrantedSkipsMalformedCredential`: `Granted(["credential:github.com?action=write","rpc:app.example.method?aud=*"])` allows the rpc and no credential.
  - In `describe_test.go`, `TestScopeDescribeCredential`: `Describe(["credential:github.com?action=proxy&action=token"])` yields one description with `Resource "credential"`, `Title "github.com"`, `Credential.Actions ["proxy","token"]`.
- [ ] **Step 2: Run** `go test ./internal/scope/` — FAIL (undefined).
- [ ] **Step 3: Implement.** Parse `credential:` with `auth.ParseGenericScope` before the `auth.ParsePermissionString` path in both `parse` and `describe`; add `"credential"` to the resources `parse` allows.
- [ ] **Step 4: Run** `go test ./internal/scope/ ./internal/atgrp/ ./internal/oauthserver/` and `golangci-lint run ./internal/scope/...` — PASS, 0 issues.
- [ ] **Step 5: Commit** — `scope: credential scopes`

### Task 3: Role policy record in `atgrp`

**Files:**
- Create: `lexicons/network/habitat/credential/rolePolicy.json`, `internal/atgrp/credential_policy.go`, `internal/atgrp/credential_policy_test.go`
- Modify: `internal/syntax/reserved.go` (collection const, `ReservedCollections`), `internal/atgrp/access.go` (`loadRoles`), `permissions.go` (`offeredToSessions`), `store.go` (`bootstrap`), `habitat.go` (`GrantBuiltinMethods`), the role-delete write path in `writes.go`
- Create: a goose migration in `cmd/pear/migrations/` modelled on `20261211200000_grant_builtin_methods.go`, with its test
- Generated: `api/habitat/credential_rolePolicy.go`, `typescript/api/src/generated/network/habitat/credential/rolePolicy.*`

**Interfaces:**
- Consumes: Task 2 `scope.Credential`, `scope.Parse`, `scope.Format`.
- Produces:
  ```go
  // internal/syntax
  const CredentialRolePolicyCollection syntax.NSID = "network.habitat.credential.rolePolicy"
  // internal/atgrp
  const AdminCredentialPolicy = "credential:*?action=proxy&action=token&action=verify&action=manage"
  var ErrNotCredentialPermission = errors.New("atgrp: not a credential permission")
  func (s *Store) PutCredentialRolePolicy(ctx context.Context, group syntax.DID, role string, permissions []string) error
  func (s *Store) DeleteCredentialRolePolicy(ctx context.Context, group syntax.DID, role string) error
  func (s *Store) ListCredentialRolePolicies(ctx context.Context, group syntax.DID) (map[string][]string, error)
  func (s *Store) AllowsCredential(ctx context.Context, group, actor syntax.DID, provider, connection string, action scope.CredentialAction) (bool, error)
  ```
- Lexicon: record, `key: any` (the role ID), one property `permissions`: array of strings, `maxLength: 100`, items `minLength 1`, `maxLength 2000`; required.
- Behaviour:
  - `PutCredentialRolePolicy` returns the store's existing role-not-found error when the role record is absent, and `ErrNotCredentialPermission` if any entry does not parse to `scope.Credential` values only. It writes the record in the members space as the group, inside `WithGroupTx`.
  - `loadRoles` fetches each role's policy record in the same `GetRecords` call (role URIs plus policy URIs) and adds its permissions to `access.Permissions` only when that role's record was found. Entries that fail to parse are skipped.
  - `offeredToSessions`: true for a `Credential` whose action is not `manage`.
  - Role delete: when a write deletes a role, its policy record is deleted in the same transaction.
  - `bootstrap` writes the admin policy; `GrantBuiltinMethods` writes it for a group whose admin role exists and has no policy record (an existing policy, even empty, is left alone).
  - The migration calls `GrantBuiltinMethods` for every group, as the existing one does.

- [ ] **Step 1: Write the lexicon and generate** — `moon run go/api:generate` and `moon run typescript/api:generate`; revert module-file rewrites.
- [ ] **Step 2: Write the failing tests** in `credential_policy_test.go` (use the package's existing test store helpers):
  - `TestCredentialPolicyNewGroupAdminHoldsEverything`: after creating a group, `AllowsCredential(group, admin, "github.com", "c1", scope.CredentialManage)` is true; a plain member gets false for `proxy`.
  - `TestCredentialPolicyGrantsToRoleHolders`: put `["credential:adp.com?action=proxy"]` on a new role `finance`, assign it to a member; they are allowed `("adp.com","c1",proxy)`, refused `token`, `manage`, and `("github.com","c1",proxy)`.
  - `TestCredentialPolicyNarrowsToNamedConnections`: policy `["credential:adp.com?connection=c1"]` allows `c1`, refuses `c2`.
  - `TestCredentialPolicyUnionsRoles`: a member with two roles holding `adp.com` and `github.com` policies is allowed both.
  - `TestCredentialPolicyRejectsOtherScopes`: `PutCredentialRolePolicy(…, ["rpc:app.example.method?aud=*"])` → `ErrNotCredentialPermission`; `["credential:x.com?action=write"]` → same; unknown role → the role-not-found error.
  - `TestCredentialPolicyDeletedWithRole`: delete the role through the group write path; `ListCredentialRolePolicies` no longer lists it.
  - `TestCredentialPolicyOrphanGrantsNothing`: write a policy record directly through the spaces store for a role ID with no role record and a membership naming that role ID; `AllowsCredential` is false.
  - `TestCredentialPolicyAuthorizeGroupScopes`: `AuthorizeGroupScopes(group, financeMember, ["credential:adp.com?action=proxy&action=token","credential:github.com"])` returns exactly `["credential:adp.com?action=proxy"]`; with the connection-narrowed policy it returns `["credential:adp.com?action=proxy&connection=c1"]`; a request for `action=manage` by the admin returns nothing for it.
  - `TestCredentialPolicySessionPermissions`: a token set from `credential:adp.com` and an authorizer who has since lost the role → `SessionPermissions(…).AllowsCredential("adp.com","c1",proxy)` is false.
  - `TestGrantBuiltinMethodsAddsAdminCredentialPolicy` (in `habitat_test.go`): a group whose admin policy record was removed gets it back; a group whose admin policy is `[]` keeps `[]`.
  - `TestRolePolicyCollectionIsReserved` (where `ReservedCollections` is tested, else in `internal/syntax`): the collection is in `ReservedCollections`.
  - The migration's test, mirroring the existing one's.
- [ ] **Step 3: Run** `go test ./internal/atgrp/ ./internal/syntax/ ./cmd/pear/migrations/` — FAIL.
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run** `go test ./internal/... ./cmd/pear/...`, `golangci-lint run ./...` — PASS, 0 issues.
- [ ] **Step 6: Commit** — `atgrp: credential role policies`

### Task 4: Role policy XRPC methods

**Files:**
- Create: `lexicons/network/habitat/credential/putRolePolicy.json`, `deleteRolePolicy.json`, `listRolePolicies.json`
- Create: `internal/pear/handlers/credential/role_policy.go`, `role_policy_test.go`
- Modify: `internal/atgrp/habitat.go` (`ConfigureMethods`), `internal/pear/routes/routes.go`, `internal/credentials/provider.go`
- Generated: `api/habitat/credential_*.go`, TypeScript equivalents

**Interfaces:**
- Consumes: Task 3 store methods.
- Produces:
  - `func (r *credentials.Registry) Requestable(id credentials.ProviderID) bool` — registered and the ID contains a `.`.
  - `network.habitat.credential.putRolePolicy` (procedure): input `{org: did, role: string, permissions: string[]}`; no output body.
  - `network.habitat.credential.deleteRolePolicy` (procedure): input `{org, role}`.
  - `network.habitat.credential.listRolePolicies` (query): params `org`; output `{policies: [{role, permissions}]}` sorted by role.
  - All three in `atgrp.ConfigureMethods`; handlers follow `internal/pear/handlers/llm/remove_connection.go` (`GroupHostCaller`, `RequireGroupMethod`).
  - `putRolePolicy` answers 400 `InvalidRequest` when a permission is not a credential permission, or names a provider that is neither `*` nor `Requestable`; 404 for an unknown role.

- [ ] **Step 1: Write lexicons and generate.**
- [ ] **Step 2: Write the failing tests** in `role_policy_test.go` (pattern: `internal/pear/handlers/llm/llm_test.go`): `TestRolePolicyPutThenList`; `TestRolePolicyPutRejectsUnknownProvider` (`credential:nosuch.example` → 400; `credential:mcp` → 400; `credential:*` and `credential:openai.com` → 200); `TestRolePolicyPutRejectsNonCredentialScope`; `TestRolePolicyPutUnknownRole` (404); `TestRolePolicyDelete`; `TestRolePolicyRequiresConfigurePermission` (a plain member → 403 on all three). In `internal/credentials`, `TestRegistryRequestable`.
- [ ] **Step 3: Run** — FAIL. **Step 4: Implement and register routes.**
- [ ] **Step 5: Run** `go test ./internal/... ./cmd/pear/...`, `golangci-lint run ./...`, then the coverage gate:
  `go test ./... -coverprofile=coverage.out && go-test-coverage --config .testcoverage.yml --profile coverage.out` — all PASS. Do not commit `coverage.out`.
- [ ] **Step 6: Commit** — `pear: credential role policy methods`

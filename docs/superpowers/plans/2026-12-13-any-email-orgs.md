# Any-Email Orgs Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let someone create an org from an experimental page with just a Google email, and invite any Google email to it with a link they send themselves.

**Architecture:** Pear gains an explicit "provision this email" operation, used only by org creation and by a new permission-checked invite endpoint; plain lookups never create identities for unmapped domains. Invites stay the groups spec's records (`org.atgrp.invite` in the invitee's `org.atgrp.inbox`), so the app's pending list, accept and revoke work unchanged. Group sign-in goes through `login.Router`, so admins with email identities reach Google.

**Tech Stack:** Go (gorm, gorilla/mux, fosite, testify), TypeScript, React, TanStack Router/Start, Effect 4, vitest, `@atproto/lex`.

**Spec:** `docs/superpowers/specs/2026-12-13-any-email-orgs-design.md`

## Global Constraints

- An email gets an identity in three cases only: it is invited, it creates an org, or its domain is mapped. Any other lookup answers "not found" and creates nothing.
- Pending invites are `org.atgrp.invite` records in the invitee's `org.atgrp.inbox`, redeemed with `org.atgrp.requestJoin`. No Habitat-only invite table or token.
- Emails sign in with Google only. No email sending, no one-time codes, no new revoke work.
- `/ui/login/create-group` does not change. Nothing links to `/ui/login/create-group-exp`.
- The create page says: "Only emails on a Google account (Gmail or Google Workspace) can be added at this time."
- Invite field label: "Handle or email". Join link: `https://app.habitat.network/join/<org DID>`.
- Follow `.claude/rules/go-conventions.md`: typedefs over raw strings, sentinel errors with `errors.Is`, no type assertions, no values in contexts.
- **Never push, and never restart the docker compose app.** Commit each task separately on the current branch; everything ships as one PR.
- No GORM model changes, so no schema migration. `moon run pear:migration-check` must still pass.

## Decisions where the spec was edited or silent

1. **Public domains stay refused.** The sentence describing this was removed from the spec, but its error list, tests and "Left to the builder" still require it. Without it, anyone picking the domain option with a Gmail address would claim `gmail.com`: every new Gmail identity would then auto-join that org. Confirmed by the user.
2. **The first option reads "Any gmail"**, from the edited Goals. The mockup still says "Any email". Confirmed by the user.
3. A missing org on an email row is stored as an empty `org_did`, which the existing NOT NULL column allows.
4. The new endpoint is `network.habitat.emaildomain.provisionMember`. That namespace is already excluded from the public API docs.
5. The endpoint requires permission to write the invite, not an `rpc:` scope, so already connected groups do not need to reconnect. It is still listed in `network.habitat.authGroup`, as the spec asks.

## Review Focus

1. **Google account differs from the named email** (wrong account picked, or `s.am@gmail.com` invited when Google reports `sam@gmail.com`): a clear 401 saying which email to use, not a server error. Task 2.
2. **The invited email already has an identity from another org:** the same DID is invited and their other memberships are untouched. Task 5.
3. **Email typed with capitals or spaces** (` Sam@Gmail.com `): the same identity as `sam@gmail.com`. Tasks 3 and 6.
4. **The same email invited twice, or already a member:** no second identity or inbox. The pending invite and link are shown again, or "already in the group". Tasks 5 and 6.
5. **Join link opened while signed in as someone else:** the page names the current account and offers to switch, rather than failing on Accept. Task 7.

## File Structure

| File | Responsibility |
|---|---|
| `internal/emaildomain/store.go` | Email rows without an org; login method defaults to Google |
| `internal/emaildomain/public.go` (new) | Which domains are public mail providers |
| `internal/identity/email.go` | `Provision`, shared with the domain path |
| `internal/login/router.go` | No auto-join without an org; `ErrWrongAccount` for every provider |
| `internal/oauthserver/oauth_server.go` | Group sign-in through the router; wrong account is a 401 |
| `internal/pearserver/emaildomain_create_org.go` | Creating an org with a creator email |
| `internal/pearserver/emaildomain_provision_member.go` (new) | The invite endpoint |
| `typescript/apps/pear-pages/src/routes/login/create-group-exp.tsx` (new) | The create page |
| `typescript/apps/app/src/server/group/invitee.ts` (new) | Turning a typed handle, DID or email into a DID |
| `typescript/apps/app/src/lib/joinLink.ts` (new) | Building the join link |
| `typescript/apps/app/src/routes/join.$org.tsx` (new) | The join page |

One PR, one or more commits per task.

---

### Task 1: Email identities without a domain

**Files:**
- Modify: `internal/emaildomain/store.go:88-123`, `internal/identity/email.go`
- Create: `internal/emaildomain/public.go`, `internal/emaildomain/public_test.go`
- Test: `internal/emaildomain/store_test.go`, `internal/identity/email_test.go`

**Interfaces:**
- Produces:
  - `func (r *EmailResolver) Provision(ctx context.Context, email emaildomain.Email, under syntax.DID) (*identity.Identity, error)`: returns the email's identity, creating it if needed. `under` is the org whose handle label names it.
  - `func (r *EmailResolver) WithTx(tx *gorm.DB) *EmailResolver`: binds the db, email store and hive to `tx`.
  - `func IsPublicDomain(domain string) bool` in `emaildomain`.
  - `Store.GetOrgDID` returns `ok == false` for a row with an empty org. `Store.GetLoginMethod` returns `LoginMethodGoogle, true` for any email row without a mapped org.

- [ ] **Step 1: Write the failing store and domain tests**

```go
// store_test.go
func TestEmailWithoutOrg(t *testing.T) {
	s, err := emaildomain.NewStore(pear_testutil.NewPearDB(t))
	require.NoError(t, err)
	sam := syntax.DID("did:web:sam.example.com")
	require.NoError(t, s.Provision(t.Context(), "sam@gmail.com", "", sam))

	_, ok, err := s.GetOrgDID(t.Context(), sam)
	require.NoError(t, err)
	require.False(t, ok)
	method, ok, err := s.GetLoginMethod(t.Context(), sam)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, emaildomain.LoginMethodGoogle, method)

	_, ok, err = s.GetLoginMethod(t.Context(), "did:web:unknown.example.com")
	require.NoError(t, err)
	require.False(t, ok)
}

// public_test.go
func TestIsPublicDomain(t *testing.T) {
	for _, d := range []string{"gmail.com", "GMAIL.com", "googlemail.com", "outlook.com",
		"hotmail.com", "live.com", "msn.com", "yahoo.com", "ymail.com", "icloud.com", "me.com",
		"mac.com", "aol.com", "proton.me", "protonmail.com", "pm.me", "gmx.com", "mail.com",
		"zoho.com", "fastmail.com", "hey.com"} {
		require.True(t, emaildomain.IsPublicDomain(d), d)
	}
	require.False(t, emaildomain.IsPublicDomain("acme.com"))
	require.False(t, emaildomain.IsPublicDomain("mail.acme.com"))
}
```

- [ ] **Step 2: Write the failing resolver tests**, using `newEmailFixture` (org `acme`, mapped to `acme.com`)

```go
func TestProvisionUnmappedEmail(t *testing.T) {
	f := newEmailFixture(t)
	sam, err := f.resolver.Provision(t.Context(), "sam@gmail.com", f.org)
	require.NoError(t, err)
	require.Equal(t, syntax.Handle("sam.acme.example.com"), sam.Handle)
	_, ok, err := f.emailStore.GetOrgDID(t.Context(), sam.DID)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, 0, f.memberships(t))

	again, err := f.resolver.Provision(t.Context(), "sam@gmail.com", f.org)
	require.NoError(t, err)
	require.Equal(t, sam.DID, again.DID)
	// Once provisioned, a plain lookup finds it, which is how they sign in.
	found, err := f.resolver.ResolveEmailIdentity(t.Context(), "sam@gmail.com")
	require.NoError(t, err)
	require.Equal(t, sam.DID, found.DID)
}

func TestProvisionMappedEmailKeepsItsDomainOrg(t *testing.T) {
	f := newEmailFixture(t)
	alice, err := f.resolver.Provision(t.Context(), "alice@acme.com", "did:web:other.example.com")
	require.NoError(t, err)
	org, ok, err := f.emailStore.GetOrgDID(t.Context(), alice.DID)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, f.org, org)
}
```

Also add `TestProvisionConcurrentSameEmail`: the body of `TestEmailResolverConcurrentSameEmail`, calling `Provision(ctx, "sam@gmail.com", f.org)`, asserting both calls succeed with the same DID. `TestEmailResolverUnknownDomain` already pins that a plain lookup creates nothing; leave it unchanged.

- [ ] **Step 3: Run them and see them fail**

Run: `go test ./internal/emaildomain/ ./internal/identity/`
Expected: build failure, `IsPublicDomain` and `Provision` undefined.

- [ ] **Step 4: Implement**

`GetLoginMethod` becomes a LEFT JOIN from `member_emails` to `domain_mappings`, treating a null method as Google. Keep a mapped org's own method, which `TestLoginRouterEmailDomain/unsupported_login_method_is_rejected` relies on.

In `email.go`, move the mint transaction out of `ResolveEmailIdentity` into an unexported helper that takes the naming org and the org to record, including its handling of `ErrEmailProvisioned`. `ResolveEmailIdentity` passes the mapped org for both. `Provision` checks for an existing identity, then a mapped domain, and otherwise names the identity under `under` and records an empty org. Update the `memberEmail`, `GetOrgDID` and `EmailResolver` comments to match.

- [ ] **Step 5: Run the tests**

Run: `go test ./internal/emaildomain/ ./internal/identity/ ./internal/login/`
Expected: PASS.

- [ ] **Step 6: Commit.** Do not push.

---

### Task 2: Sign-in and connecting a group with Google

**Files:**
- Modify: `internal/login/router.go:73-161`, `internal/oauthserver/oauth_server.go:602-625,1122`, and `completeGroupCreate` in `internal/oauthserver/group_create.go:353`
- Test: `internal/login/router_test.go`, `internal/oauthserver/oauth_server_test.go`

**Interfaces:**
- Consumes: the store behavior from Task 1.
- Produces: `var ErrWrongAccount = errors.New("signed in with a different account")` in `login`. `Router.Exchange` wraps it when the provider's login ID doesn't match, for both email (case-insensitive) and PDS (exact DID) sign-ins. The signature is unchanged.

- [ ] **Step 1: Write the failing router tests**

```go
func TestLoginRouterEmailWithoutOrg(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	sam := syntax.DID("did:web:sam.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "sam@gmail.com", "", sam))
	google := &stubProvider{loginID: "sam@gmail.com"}
	router := &login.Router{
		Pds: &stubProvider{}, Google: google, EmailStore: emailStore, Groups: groups,
	}
	_, _, _, err := router.Authorize(t.Context(), sam)
	require.NoError(t, err)
	require.Equal(t, "sam@gmail.com", google.loginHint)
	require.NoError(t, router.Exchange(t.Context(), sam, url.Values{}, ""))
	member, err := groups.IsMember(t.Context(), orgDID, sam)
	require.NoError(t, err)
	require.False(t, member)

	google.loginID = "mallory@gmail.com"
	err = router.Exchange(t.Context(), sam, url.Values{}, "")
	require.ErrorIs(t, err, login.ErrWrongAccount)
}

func TestLoginRouterRemovedInviteeStaysRemoved(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	owner, sam := syntax.DID("did:web:owner.example.com"), syntax.DID("did:web:sam.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "sam@gmail.com", "", sam))
	require.NoError(t, groups.Admit(t.Context(), orgDID, owner))
	require.NoError(t, groups.Admit(t.Context(), orgDID, sam))
	require.NoError(t, groups.DeleteMembership(t.Context(), orgDID, sam))
	router := &login.Router{
		Google: &stubProvider{loginID: "sam@gmail.com"}, EmailStore: emailStore, Groups: groups,
	}
	require.NoError(t, router.Exchange(t.Context(), sam, url.Values{}, ""))
	member, err := groups.IsMember(t.Context(), orgDID, sam)
	require.NoError(t, err)
	require.False(t, member)
}

func TestLoginRouterPDSWrongAccount(t *testing.T) {
	router := &login.Router{Pds: &stubProvider{loginID: "did:plc:mallory"}}
	err := router.Exchange(t.Context(), "did:plc:alice", url.Values{}, "")
	require.ErrorIs(t, err, login.ErrWrongAccount)
}
```

- [ ] **Step 2: Write the failing group sign-in tests**

Give `runOpensocialSignIn` a third parameter `emailAdmin bool`. When true, the router has a PDS provider that fails the test if called, the passthrough provider as `Google`, and an `EmailStore` where `adminDID` is provisioned as `admin@gmail.com` with no org. Add `emaildomain.Models()` to that test's database. Add two cases:

- `TestHandleOpensocialSignInE2E/email admin consents`: the flow completes with a token whose subject is `orgDID`, as in "admin consents".
- `TestHandleOpensocialRejectsWrongAccount`, for an email admin and a PDS admin: the provider's `Exchange` returns a different login ID, the callback answers 401, and no token is issued.

Add one callback test for an ordinary sign-in (no group) whose provider returns a different email: status 401, body containing `sign in with sam@gmail.com`.

- [ ] **Step 3: Run them and see them fail**

Run: `go test ./internal/login/ ./internal/oauthserver/`
Expected: build failure, `ErrWrongAccount` undefined.

- [ ] **Step 4: Implement**

- `provisionEmailMember` does nothing when `GetOrgDID` reports no org.
- `Exchange` compares the login ID in both branches. Keep the text `login id mismatch` in the wrapped error, which existing tests assert. For email sign-ins the error also says `sign in with <email>`.
- `HandleOpensocial` calls `o.loginRouter.Authorize(ctx, memberID)`. The group branch of `HandleCallback` calls `o.loginRouter.Exchange(ctx, hop.GroupAuthorizer, ...)` in place of `Pds.Exchange` and its own ID comparison.
- All three `Exchange` callers answer `ErrWrongAccount` with `httpx.WriteUnauthorized` and the error's message. Other errors stay server errors.

- [ ] **Step 5: Run the tests**

Run: `go test ./internal/login/ ./internal/oauthserver/`
Expected: PASS, including the existing group and end-to-end sign-in tests. If an existing test's stub returns an unrelated login ID, fix the stub, not the check.

- [ ] **Step 6: Commit.** Do not push.

---

### Task 3: Create an org with a creator email

**Files:**
- Modify: `lexicons/network/habitat/emaildomain/createOrg.json`, `internal/pearserver/emaildomain_create_org.go`, `internal/pearserver/server.go`, `internal/pearserver/testutil/server.go`
- Regenerate: `api/habitat/`, `typescript/api/src/generated/`
- Test: `internal/pearserver/emaildomain_create_org_test.go`

**Interfaces:**
- Consumes: `EmailResolver.Provision`, `EmailResolver.WithTx`, `emaildomain.IsPublicDomain` (Task 1).
- Produces:
  - `createOrg` input `{handle, domain?, creatorEmail?, displayName?, description?}`, only `handle` required in the schema. Output is unchanged: `{org}`.
  - Errors: `HandleTaken` 409, `DomainTaken` 409, `PublicDomain` 400, `InvalidEmail` 400, and `InvalidRequest` 400 for a bad handle or when neither `domain` nor `creatorEmail` is given.
  - `PearServer.emailResolver *habitat_identity.EmailResolver`, set from `app.EmailResolver`. `testutil.TestServer` builds one over its own DB and hive and passes it to `pearapp.App`.

- [ ] **Step 1: Update the lexicon and regenerate**

Add the properties and errors above, and rewrite the description: with `creatorEmail` that person is the admin at once; without it, the first sign-in at `domain` is.

Run: `go run ./cmd/lexgen` then `moon run typescript/api:generate`
Expected: `NetworkHabitatEmaildomainCreateOrgInput` has `CreatorEmail`, `DisplayName` and `Description`. Check `git diff --stat api typescript/api` shows only createOrg changes.

- [ ] **Step 2: Write the failing tests**

Change the test file's `create` helper to take a `habitat.NetworkHabitatEmaildomainCreateOrgInput` and return the error name as well. Keep every existing case, passing `{Handle, Domain}`. Add:

- `creator email makes an invite-only org`: input `{Handle: "acme", CreatorEmail: " Sam@Gmail.com ", DisplayName: "Acme Inc"}`. Status 200; `EmailDomainStore.GetDID("sam@gmail.com")` is found; their membership roles are `[]string{atgrp.AdminRole, atgrp.MemberRole}`; `IsConfirmedMember` is true; `LookupDomain("gmail.com")` is not found; `About.DisplayName` is `"Acme Inc"`.
- `creator email with a domain`: `{Handle: "acme", CreatorEmail: "alice@acme.com", Domain: "acme.com"}`. The domain maps to the org, alice is admin, and `GetOrgDID(alice)` is the org.
- `creator who already has an identity`: create two orgs with the same `CreatorEmail`; the DID is the same and is admin of both.
- `refuses public domains`: `{Handle: "acme", Domain: "Gmail.com"}` gives 400 `PublicDomain`, with and without `CreatorEmail`, and the handle is still free afterwards.
- `refuses a bad creator email`: `"not an email"` gives 400 `InvalidEmail`.
- `refuses neither email nor domain`: 400.
- `a taken handle leaves nothing behind`: after `acme` exists, `{Handle: "acme", CreatorEmail: "new@gmail.com"}` gives 409 `HandleTaken`, and `GetDID("new@gmail.com")` is not found.

- [ ] **Step 3: Run them and see them fail**

Run: `go test ./internal/pearserver/ -run TestServer_CreateEmailDomainOrg`
Expected: FAIL on the new cases.

- [ ] **Step 4: Implement**

Trim and parse `creatorEmail` with `emaildomain.ParseEmail`. In the existing transaction, in this order: create the group (`DisplayName` falls back to the handle); map the domain if given; `emailResolver.WithTx(tx).Provision(ctx, email, org)`; `groups.WithTx(tx).Admit(ctx, org, creator)`. Mapping first means a creator at the new domain is recorded under it. Update the handler's comment: creating an org still grants the caller nothing, since only the named Google account can sign in.

- [ ] **Step 5: Run the tests**

Run: `go test ./internal/pearserver/ ./cmd/pear/...`
Expected: PASS.

- [ ] **Step 6: Commit.** Do not push.

---

### Task 4: The experimental create page

**Files:**
- Create: `typescript/apps/pear-pages/src/routes/login/create-group-exp.tsx`
- Regenerated by the build: `typescript/apps/pear-pages/src/routeTree.gen.ts`

**Interfaces:**
- Consumes: `POST /xrpc/network.habitat.emaildomain.createOrg` (Task 3), same origin, JSON.

pear-pages has no test setup, so this task is verified by the type check, the build and the browser.

- [ ] **Step 1: Build the page** at route `/login/create-group-exp`, with `pageTitle("Create an organization")`

Follow the field markup in `create-group.tsx`, but submit with `fetch` and no loader, since no sign-in is in progress. Copy, exactly:

- Heading "Create an organization", with an "Experimental" badge.
- Fields: "Organization name", "Handle" (pattern `[a-zA-Z0-9]([a-zA-Z0-9\-]{0,61}[a-zA-Z0-9])?`, sent in lowercase, previewing `<handle>.id.habitat.network`), "Description", and "Your email" (`type="email"`, hint "You'll be the admin.").
- "How do people sign in?" radio group:
  - "Any gmail", hint "You invite each person." (default)
  - "Emails at my domain", hint "Anyone @<domain of the typed email> can join."
- Notice above the button: "Only emails on a Google account (Gmail or Google Workspace) can be added at this time."
- Button "Create organization", "Creating..." while pending.
- On success, replace the form with "<name> is ready. Sign in at app.habitat.network with <email> to connect it and invite people.", where `app.habitat.network` links to `https://app.habitat.network/login`.

The domain option sends `domain` as the part of the email after the last `@`. The other option omits `domain`.

Errors go on their field: `HandleTaken` "That handle is taken. Try another one."; `InvalidEmail` "Enter a valid email address."; `DomainTaken` "That domain already has an organization."; `PublicDomain` "That's a public email provider. Choose Any gmail instead." (the last two on the radio group). Anything else, including a network failure, shows under the form: "Couldn't create the organization. Try again."

- [ ] **Step 2: Type check and build**

Run: `moon run pear-pages:build`
Expected: success, and `routeTree.gen.ts` contains `/login/create-group-exp`.

- [ ] **Step 3: Check it in a browser**

Ask the user whether their dev app is running, rather than starting or restarting it. Open `/ui/login/create-group-exp` directly and check: creating with each option, a taken handle, a Gmail address with the domain option, and that the typed values survive an error. Confirm `/ui/login/create-group` looks the same as before.

- [ ] **Step 4: Run the checks so far**

Run: `go test ./internal/... ./cmd/pear/...`, `moon run root:lint-check`, `moon run pear:migration-check`
Expected: PASS. Run `moon query tasks` if a task ID doesn't resolve.

- [ ] **Step 5: Commit.** Do not push.

---

### Task 5: Provision an invited email

**Files:**
- Create: `lexicons/network/habitat/emaildomain/provisionMember.json`, `internal/pearserver/emaildomain_provision_member.go`, `internal/pearserver/emaildomain_provision_member_test.go`
- Modify: `internal/pearserver/routes.go`, `lexicons/network/habitat/authGroup.json`
- Regenerate: `api/habitat/`, `typescript/api/src/generated/`

**Interfaces:**
- Consumes: `EmailResolver.Provision` and `WithTx` (Task 1), `PearServer.emailResolver` (Task 3).
- Produces: procedure `network.habitat.emaildomain.provisionMember`, input `{email: string}`, output `{did: did}`. Errors: `InvalidEmail` 400, `NotAuthorized` 403. Handler `func (p *PearServer) ProvisionEmailMember(w http.ResponseWriter, r *http.Request)`.

- [ ] **Step 1: Write the lexicon, add the method to `authGroup.json`'s `lxm` list in alphabetical order, and regenerate** with the Task 3 commands.

- [ ] **Step 2: Write the failing tests**, using `newGroupWrites` (group `gardeners`; `owner` is admin, `g.plain` is a member)

- `an admin's session provisions the email`: as `g.asGroup(owner)`, posting `{Email: " Sam@Gmail.com "}` gives 200 and a DID equal to `EmailDomainStore.GetDID("sam@gmail.com")`. `SpaceStore.GetSpacePolicy(atgrp.InboxSpace(did))` satisfies `atgrp.IsInboxPolicy`. They are not yet a member of the group.
- `again returns the same identity`: a second post gives 200 and the same DID.
- `an email that already has an identity`: provision it first under another group and admit it there. The same DID is returned and the other membership is unchanged.
- `the spec invite can be redeemed`: write an `org.atgrp.invite` into the inbox as the group through the server's `CreateRecord` handler, then `g.groups.Join(ctx, g.group, did, inviteURI)` succeeds with roles `[]string{atgrp.MemberRole}`.
- `refuses a member who can't invite`: `g.asGroup(g.plain)` gives 403, and `GetDID` finds nothing.
- `refuses an authorizer who left the group`: 403, nothing created.
- `refuses a personal session`: `g.asAccount(owner)` gives 403, nothing created.
- `refuses a bad email`: 400 `InvalidEmail`.

- [ ] **Step 3: Run them and see them fail**

Run: `go test ./internal/pearserver/ -run TestServer_ProvisionEmailMember`
Expected: build failure, `ProvisionEmailMember` undefined.

- [ ] **Step 4: Implement**

Authenticate with `authn.ValidatorMethodOAuth` and require `AsGroupSession`. In one transaction, provision the email under `session.Group`, then call `p.groups.WithTx(tx).AuthorizeSessionWrites` for a `spaces.WriteCreate` of `atgrp.InviteCollection` in `atgrp.InboxSpace(did)`. Returning its error rolls the identity back, so a refused caller creates nothing, and the check is the same one the invite write gets. Answer errors with `writeAtgrpError`.

After the commit, create the inbox with `p.lifecycle.Create(ctx, did, atgrp.InboxSpaceType, "self", spaces.Policy{Type: spaces.PolicyMemberSpace, PublicWrite: true})`, ignoring both "already exists" errors that `CreateSpace` checks for. A failure there is safe to retry.

- [ ] **Step 5: Run the tests**

Run: `go test ./internal/pearserver/ ./internal/scope/ ./internal/atgrp/`
Expected: PASS.

- [ ] **Step 6: Commit.** Do not push.

---

### Task 6: Invite by email in the app

**Files:**
- Create: `typescript/apps/app/src/server/group/invitee.ts`, `typescript/apps/app/src/lib/joinLink.ts`
- Modify: `typescript/apps/app/src/server/fns/manage.ts:110-146`, `typescript/apps/app/src/routes/_member/g.$org/members.tsx`, `typescript/internal/src/components/HandleCombobox.tsx`
- Test: `typescript/apps/app/test/invitee.test.ts` (new), `typescript/apps/app/test/joinLink.test.ts` (new), `typescript/internal/src/components/HandleCombobox.test.tsx`

**Interfaces:**
- Consumes: `network.habitat.emaildomain.provisionMember` (Task 5), from the generated `api`.
- Produces:
  - `isEmail(value: string): boolean` in `invitee.ts`: contains an `@` after its first character and doesn't start with `did:`.
  - `resolveInvitee(org: DidString, typed: string)`: an Effect yielding the invitee's `DidString`, failing with `BadRequest`.
  - `joinLink(origin: string, org: string): string` giving `<origin>/join/<org>`.

- [ ] **Step 1: Write the failing tests**

`invitee.test.ts`, with `FakePear` and `fakeXrpc` as in `groupWrites.test.ts`, and a fake `OAuth` service whose resolver records its calls:
- `" Sam@Gmail.com "` makes one `provisionMember` call as `["group", ORG]` with body `{ email: "sam@gmail.com" }`, returns its DID, and never calls the resolver.
- `"@alice.test"` and `"did:plc:alice"` go to the resolver and make no `provisionMember` call.
- A `NotAuthorized` answer fails with "Your roles don't let you invite people to this group."
- `InvalidEmail` fails with "Enter a valid email address."
- A `MethodNotImplemented` answer or a 404 fails with "This group isn't hosted on Habitat, so it can't invite by email. Use their handle."

`joinLink.test.ts`: `joinLink("https://app.habitat.network", "did:web:x.id.habitat.network")` is `"https://app.habitat.network/join/did:web:x.id.habitat.network"`.

`HandleCombobox.test.tsx`: typing `sam@gmail.com` makes no typeahead or resolve request and shows no "No matching accounts" hint; typing `@alice` still searches.

- [ ] **Step 2: Run them and see them fail**

Run: `pnpm -C typescript/apps/app test` and `pnpm -C typescript/internal exec vitest run src/components/HandleCombobox.test.tsx`
Expected: FAIL, modules not found and an unexpected typeahead request.

- [ ] **Step 3: Implement the server side and the combobox**

`inviteMember` uses `resolveInvitee` after its `requireCan` check; the rest is unchanged, so an email that is already a member or already invited behaves as a handle does. In `HandleCombobox`, an email disables the query, including while the debounced value catches up, and counts as complete.

- [ ] **Step 4: Update the members page**

- Label "Handle or email", placeholder "Search by name or handle, or enter an email".
- After a successful invite, the dialog stays open and shows "Invited <what was typed>. Send them this link:", the link in a read-only input, a "Copy link" button, and "Done". Remove the success toast.
- Each pending row gets a "Copy link" button beside Revoke.
- Copying uses `navigator.clipboard.writeText(joinLink(window.location.origin, org))`, with a "Link copied" toast, or an error toast if the browser refuses.
- The empty state reads "Invite someone by their handle or email, then send them the link."

- [ ] **Step 5: Run the tests, type check and lint**

Run: the Step 2 commands, plus `pnpm -C typescript/apps/app exec tsc --noEmit`
Expected: PASS. `e2e/harness` fills the invite field by its label, so update any "Handle or DID" there too (`grep -rn "Handle or DID" e2e typescript`).

- [ ] **Step 6: Commit.** Do not push.

---

### Task 7: The join page

**Files:**
- Create: `typescript/apps/app/src/routes/join.$org.tsx`
- Modify: `typescript/apps/app/src/server/oauth.ts:122-125`, `typescript/apps/app/src/server/fns/auth.ts`
- Test: `typescript/apps/app/test/signInReturn.test.ts` (new)

**Interfaces:**
- Consumes: `myInvitesQuery`, `myGroupsQuery`, `acceptInvite`, `signOut`, `SignInForm`.
- Produces:
  - `OAuthAppState`'s member kind becomes `{ kind: "member"; joinOrg?: DidString }`.
  - `startLogin` takes `{ handle: string, joinOrg?: DidString }`.
  - `afterMemberSignIn(state: { joinOrg?: string }): OAuthRedirect` in `server/oauth.ts`, and `OAuthRedirect` gains `{ to: "/join/$org"; params: { org: string } }`.
  - `getMemberIfSignedIn(): Promise<Member | null>`: like `getMember`, without the redirect to `/login`.

- [ ] **Step 1: Write the failing test** for `afterMemberSignIn`

- `{ joinOrg: "did:web:org.example" }` gives `{ to: "/join/$org", params: { org: "did:web:org.example" } }`.
- `{}` gives `{ to: "/" }`.
- `{ joinOrg: "https://evil.example" }` gives `{ to: "/" }`: only a DID is followed, so the link can't send anyone elsewhere.

- [ ] **Step 2: Run it and see it fail**

Run: `pnpm -C typescript/apps/app test`
Expected: FAIL, `afterMemberSignIn` is not exported.

- [ ] **Step 3: Implement the sign-in changes.** `completeOAuth`'s member branch returns `afterMemberSignIn(appState)` after `ensureInbox`, in place of `{ to: "/" }`.

- [ ] **Step 4: Build the page**, outside the `_member` layout so signed-out people see it

- **Signed out:** "You've been invited to join an organization on Habitat", "Sign in with the email or handle that was invited.", and `SignInForm`, which calls `startLogin` with `joinOrg`. Don't show the org's name, since nobody is signed in to read it.
- **Signed in with an invite whose `org` matches:** the org's avatar and name, and "Accept", which calls `acceptInvite` and goes to `/g/$org`.
- **Already a member** (`myGroupsQuery` has the org): redirect to `/g/$org`.
- **Signed in without an invite:** "No invite for <handle>. Sign in with the email that was invited.", with "Use a different account", which signs out and shows the form, and "Check again", which refetches the invites, since an invite to an outside PDS can take several seconds to arrive.
- An `$org` that isn't a DID: the app's not-found page.

Fetch invites fresh on load (`staleTime: 0`).

- [ ] **Step 5: Run the tests and type check**

Run: `pnpm -C typescript/apps/app test` and `pnpm -C typescript/apps/app exec tsc --noEmit`
Expected: PASS.

- [ ] **Step 6: Check the whole flow with real Google accounts**

This can't be automated: the e2e bed has no Google sign-in and doesn't resolve emails through Habitat. Ask the user for two Google accounts, and tell them when the app needs a restart.

1. Create an org at `/ui/login/create-group-exp` with account A.
2. Sign in to the app as A, connect the org under Organizations, and see Google rather than a PDS.
3. Invite account B's email and copy the link.
4. Open the link in a private window, sign in as B, accept, and land in the org.
5. Open the link as A, who is already a member, and land in the org.
6. Create a second org, open its join link as B, who wasn't invited to it, and see the "No invite" message.
7. Remove B, have B sign in again, and confirm B is still out.
8. Look up an email nobody invited on the app's login page and see "not set up".

- [ ] **Step 7: Run the existing group e2e suite** if the user is happy for the Docker test bed to run: `moon run e2e:test -- tests/groups.spec.ts`
Expected: PASS.

- [ ] **Step 8: Commit.** Do not push. Remind the user of the two release steps: the Google OAuth app must be External and published, and the updated `network.habitat.authGroup` permission set must be published.

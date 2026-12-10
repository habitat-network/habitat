# Pear user session — design

Status: approved in conversation 2026-12-10. Written against the `demo` branch.

## Intent

Pear has no lasting notion of "this browser is signed in as this person".
The `habitat_login_hint` cookie only remembers *who* last signed in; every
authorize request still bounces through the PDS or Google to prove it. The
only cookie session (`auth-session`, 10 minutes) carries one in-flight
authorize request.

We want a general, revocable user session on pear's own origin that:

1. lets an authorize request skip the provider hop when the browser already
   holds a session for the account being signed in, and
2. lets pear-pages pages outside the OAuth flow (first: the memory share
   page, see `2026-12-10-mcp-memories-design.md`) know who is looking at them.

## Goals

- A session is created whenever a *person* finishes a provider login through
  pear.
- An authorize request for that same account, in that browser, goes straight
  to consent (or straight to completion when it requests no scopes).
- The session can be ended server-side (`forget-login`), and expires on its
  own after 30 days.
- Pear-pages can ask "who am I?" and can start a sign-in that returns to a
  pear-pages page.

## Non-goals

- Single sign-on for sibling apps. The cookie is host-only on pear; apps keep
  getting their own tokens through OAuth. The login-hint cookie stays as is.
- Replacing the `auth-session` flow cookie or the admin cookie.
- Skipping consent. Consent is still shown whenever scopes are requested.
- A session-management UI (list / revoke other devices).

## Anti-goals

- A session must never sign a browser in as an account other than the one
  that authenticated. No "closest match", no falling back from a mismatched
  session.
- A session must never outlive sign-out or its expiry because of a stateless
  token.
- An org (group) DID is never the subject of a session; sessions belong to
  people.

## Approaches

1. **Server-side session in keyval (chosen).** Random ID in an HttpOnly
   cookie; the record lives in a keyval namespace. Revocable by deleting the
   record. Costs one keyval read per use.
2. **Signed stateless cookie**, like the login hint. Less code, but it cannot
   be revoked before it expires, which fails the sign-out goal.
3. **Lengthen the `auth-session` cookie.** Rejected: it is `SameSite=None`,
   scoped to one authorize request, and client-side only.

## Design

### The session

- New package `internal/usersession` (name is the builder's call) owning
  creation, lookup, and deletion. It depends on a `keyval.Store` namespaced
  for it (new namespace created in `cmd/pear/components.go`).
- Record: `{ DID, CreatedAt }`, stored under the session ID with a 30-day
  TTL. Fixed lifetime, no sliding renewal (my call: simplest; matches the
  login-hint cookie's 30 days, so the hint and the session lapse together).
- Session ID: `crypto/rand` text with at least 128 bits of entropy.
- Cookie: name `habitat_session`, `HttpOnly`, `Secure`, `SameSite=Lax`,
  `Path=/`, host-only (no `Domain`), `Max-Age` 30 days. Lax is enough because
  authorize requests arrive as top-level navigations and pear-pages is
  same-origin.
- API sketch (builder may adjust):
  - `Start(ctx, w, did) error` — replaces any existing session cookie.
  - `Read(ctx, r) (Session, bool)` — false for no cookie, unknown ID, expired.
  - `End(ctx, w, r) error` — deletes the record and expires the cookie;
    succeeds when there is no session.

### Creating a session

In `OAuthServer.HandleCallback`, at the points where a person has just
authenticated with their provider:

- the personal login branch (where `o.loginHint.set` is called today), for
  subject DID;
- the org sign-in branch, for the *authorizer* (the member whose nested PDS
  login just succeeded) — never for the org DID;
- the group-create branch, for the creator, on the same rule.

### Using a session to skip the provider hop

- `HandleAuthorize` (personal account): after the subject is resolved (from
  the login hint parameter, or from the remembered-login cookie), if a session
  exists, its DID equals the subject, and the request does not ask for the
  account prompt (`asksForAccount`: `prompt=login` or `select_account`), skip
  `loginRouter.Authorize` and call `continueToConsent` with
  `loginProof{RequestKey, Subject}` directly. Otherwise behave exactly as
  today.
- `HandleMCPAuthorize` / `HandleMCPAuthorizeSubmit`: same rule once the handle
  resolves to a subject. On `demo`, MCP-client authorizations always show
  consent (the server/tool picker, `mcp_consent.go`); the skip lands there. In addition, when the request carries no usable
  login hint but a session exists, `HandleMCPAuthorize` may use the session's
  DID as the subject and skip the handle prompt page (subject to
  `asksForAccount`).
- `HandleOpensocial` (org sign-in): when the member is resolved and a session
  exists for that member DID, skip the nested PDS login. `requireGroupAuthorizer`
  (live membership check) still runs, and the proof carries
  `Authorizer = member`.
- Skipping still has to leave the account usable. If the provider keeps
  credentials that the provider hop would have refreshed (PDS OAuth tokens in
  `internal/pdsoauth`), the skip is only taken when pear still holds usable
  credentials for the account; otherwise fall through to the normal provider
  login. The builder decides how to check this per provider; if no cheap check
  exists for a provider, that provider is not skipped.
- If the session's account can no longer sign in (the same condition that
  today clears a remembered login), end the session and fall back to the
  normal flow.

### Ending a session

- `POST /oauth/forget-login` (`HandleForgetLogin`) ends the session as well as
  clearing the login-hint cookie.

### Pear-pages surface

- `GET /ui-api/session` (path is the builder's call, same origin as `/ui/`)
  returns `{ did, handle }` for the current session, or 401.
- `GET /ui-api/sign-in?return_to=/ui/...` starts a first-party sign-in whose
  only outcome is a session, then redirects to `return_to`:
  - `return_to` must be a same-origin path under `/ui/`; anything else is
    rejected.
  - With a valid session it redirects immediately.
  - Otherwise it runs the existing sign-in UI (handle prompt → provider login)
    and, on the provider callback, starts the session and redirects to
    `return_to` instead of going to consent. How this is threaded through the
    existing flow (e.g. a `loginHop` variant carrying `ReturnTo` rather than a
    PAR request) is left to the builder; it must not mint OAuth tokens.
- A small pear-pages helper (`useSession` / `requireSession(returnTo)`) wraps
  these two endpoints.

### Which account wins (my call)

Precedence for the subject of an authorize request: an explicit login hint
on the request, then the session, then the remembered-login cookie. So:

- A session with no login hint is used as the subject, in `HandleAuthorize`
  and `HandleMCPAuthorize` alike; the disambiguation / handle prompt is
  skipped.
- An explicit hint naming a different account than the session takes the
  normal provider login for the hinted account, and that login replaces the
  session.
- `prompt=login` / `select_account` ignores the session and shows the prompt,
  which remains the way to switch accounts.
- `HandleCreateGroup` is never skipped: the creator always does a provider
  login.

### Findings from review

- `pdsoauth.Store.GetSession` (`internal/pdsoauth/store.go:30-68`) can cheaply
  tell whether pear holds PDS credentials for a DID, but not whether the
  refresh token still works. "Usable credentials" means presence.
- `POST /oauth/forget-login` has no callers today; apps clear the hint cookie
  from JavaScript (`typescript/internal/src/authManager.ts:94-98`). See open
  questions.

## Decisions (answered 2026-12-10)

1. **App sign-out does not end the pear session, for now.** Signing out of
   an app only clears that app's own state and the hint cookie, as today.
   The session ends by expiry or by `POST /oauth/forget-login`. Known
   consequence, accepted: after app sign-out, the next sign-in in that
   browser goes straight to consent. No SDK or app change in this project.
2. **Google (email-domain) accounts are skipped too.** On every skip, for
   every provider, pear re-checks what it can without side effects: the
   account still resolves, and for an org sign-in the member is still a
   member (`requireGroupAuthorizer`). The Workspace account is not
   re-verified during the session's lifetime.

## Constraints

- Go conventions in `.claude/rules/go-conventions.md`: constructor taking
  interfaces, no context values, typed IDs, test-first (go-tdd skill).
- keyval entries need an explicit TTL; no new table or migration is needed.
- The session cookie must not be readable from JavaScript and must not be
  sent to sibling subdomains.

## Testing

- Unit tests for the session package: start/read/end, expiry reads as absent,
  tampered or unknown ID reads as absent.
- oauthserver tests: second authorize for the same account skips the provider
  and lands on consent; mismatched account, `prompt=login`, expired session
  and ended session all take the provider hop; org sign-in skips the nested
  login but still enforces membership; forget-login ends the session.
- Sign-in endpoint: rejects off-origin and non-`/ui/` `return_to`.

## Left to the builder

- Package and endpoint names, exact API shape.
- How provider-credential freshness is checked for the skip.
- How the first-party sign-in reuses the existing login hop machinery.

# MCP memories (`create_memory`) — design

Status: approved in conversation 2026-12-10. Written against the `demo`
branch (MCP scopes, `authn.MCPSession`). Depends on
`2026-12-10-pear-user-session-design.md`, which is built first.

## Intent

MCP clients (Claude, etc.) connected to an org's Habitat endpoint should be
able to *remember things* for the org: write a short note that later shows up
in `get_context` search and in the Habitat app. The person, not the model,
decides who can see each memory, and is asked at creation time through MCP
elicitation.

## Goals

- A `create_memory` tool on pear's MCP server that saves a note.
- At creation the user is asked who to share it with: everyone in the org,
  only themselves, or specific members.
- Org-wide memories live in one shared space,
  `network.habitat.memory.space/self`, owned by the org.
- Memories with narrower access each get their own space holding the note
  record.
- Choosing specific members happens on a pear-pages page, reached through
  URL-mode elicitation.
- Memory notes are searchable by default.
- A "Memories" page in the app lists the memories the signed-in member is
  allowed to read, and nothing else.

## Non-goals

- Editing or deleting a memory, or changing its sharing after creation. v1
  is create and read. My call: deleting needs either a new trusted endpoint
  or wider, republished app permission sets (the creator is only manager of
  a per-memory space; only the owning org can delete it), which is its own
  piece of work.
- Cleaning up access when someone leaves the org. Relation grants do not
  depend on membership today (same as docs); not changed here.
- Creating memories from the app UI.
- Update/delete/list memory tools over MCP. Reading is already covered by
  `get_context` + `get_record`.
- Sharing with people outside the org, or world-public memories. "Public"
  means every member of the org.

## Anti-goals

- The model must never choose the audience. Without an answer from the user,
  a memory is private to its creator.
- A memory must never be visible, in search, `get_record`, or the app, to a
  member who was not granted access.
- The share page must never act for anyone but the note's creator.

## Approaches

For where restricted memories live:

1. **Org-owned space per memory, relation policy (chosen).** Same shape as
   docs: `network.habitat.relationspace.policy`, creator is manager, chosen
   members are readers. The org's space stream sees it, so the app can index
   it, and search already scopes org-owned spaces by what the caller can read.
   Needs trusted server code to create the space, since a member's token can
   only create spaces under their own DID.
2. **User-owned space per memory, member-list policy.** The user's own token
   could create it, but the app's indexer (driven by the org's stream) and the
   org's search config would not see it. Rejected.
3. **One shared space with per-record ACLs.** Spaces are the permission
   boundary in this system; there is no per-record access. Rejected.

For asking the user:

1. **Form elicitation for the three-way choice, URL elicitation only for
   "specific people" (chosen).** Most answers finish inside the client; the
   browser is only opened when a member list is needed.
2. **Always URL.** One code path, but opens a browser for the common
   "everyone" case.
3. **Form with a multi-select of members.** No browser, but puts the org's
   roster into the client and depends on newer schema support.

## Design

### Lexicons

- `network.habitat.memory.space` — `type: "space"`, `key: "any"`, title
  "Memory", collections `["network.habitat.memory.note"]`.
- `network.habitat.memory.note` — `type: "record"`, `key: "tid"`:
  - `content` (string, required) — the note, markdown allowed.
  - `title` (string, optional) — short label; UIs fall back to the first line
    of `content`.
  - `createdBy` (did, required), `createdAt` (datetime, required).
  - `client` (string, optional) — name of the MCP client that wrote it.
- Regenerate Go (`moon run go/api:generate`) and TS
  (`moon run typescript/api:generate`). Embed the space declaration in
  `lexicons/atgrp.go` if permission sets need to name it.

### Where a memory is stored

| Audience | Space | Policy |
| --- | --- | --- |
| Everyone in org | `at:space/<org>/network.habitat.memory.space/self` | `org.atgrp.policy`, grant `member` read + write |
| Private | `at:space/<org>/network.habitat.memory.space/<tid>` | relation policy; creator = manager |
| Specific people | same as "private" | plus each chosen member = reader |

- The note record is always written to the **creator's repo** in that space,
  rkey a fresh TID. Authorship is therefore intrinsic.
- The shared `self` space is created lazily on first use, tolerating
  "already exists".
- Space creation is done by trusted server code (`atgrp.Store.CreateSpace`
  for `self`, `spacepolicy.Lifecycle.Create` + `perms.Store.SetUserRelation`
  for per-memory spaces) after checking the caller is a member of the org
  named in the MCP endpoint path. Chosen members must be members of that org.

### A memory service

New package (`internal/memory`, name is the builder's call) that owns the
above and is used by both the MCP tool and the share page:

- `Stage(ctx, org, creator, draft) (StageID, error)` — puts the draft in a
  keyval namespace for 15 minutes.
- `Commit(ctx, stageID, actor, audience) (SpaceRecordURI, error)` — verifies
  `actor` is the draft's creator and still an org member, creates what the
  table above says, writes the record, and replaces the staged draft with a
  small "committed, here is the URI" marker (same TTL). Committing twice
  returns the same URI rather than writing twice.
- `Status(ctx, stageID, actor)` — pending / committed (URI) / gone.
- `Discard(ctx, stageID, actor)`.

`audience` is a discriminated type: everyone / private / members(list).

### The `create_memory` tool

Input: `content` (required), `title` (optional). No audience argument.

This is the MCP server's first write path. The tool acts as the request's
`authn.MCPSession` (`sessionAt(req, org)` in `internal/mcpserver/session.go`):
the creator is `session.Actor` (the token's subject, or the member who
authorized a group session) and the org is the endpoint's org. It is one of
Habitat's own tools, so the `mcp_tool:` grant, which governs connected
servers, does not apply to it.

Flow, by what the client supports (`req.ClientCapabilities().Elicitation`):

1. **No elicitation.** Commit as *private*. The result says it was saved
   privately because the client cannot ask.
2. **Form supported.** Stage the draft, then ask:

   > Who should be able to see this memory?
   > ( ) Everyone in *Org name*   ( ) Private   ( ) Specific people…

   "Specific people…" is offered only if the client also supports URL mode.
   - *Everyone* / *Private* → commit, return the record URI and audience.
   - *Specific people* → step 3.
   - Decline or cancel → discard; result says nothing was saved.
3. **URL elicitation** to `<pear origin>/ui/memory/share?id=<stageID>`,
   `elicitationId = stageID`. If the user accepts, the tool waits (bounded,
   about 5 minutes, and until the request is cancelled) for the stage to become
   committed, then returns the URI. If the wait runs out, the result says the
   memory will be saved when the user finishes the page; the page commits on
   its own either way. On commit the server also sends
   `notifications/elicitation/complete` when the MCP session is still
   reachable (best effort).
4. **URL supported but not form.** Go straight to step 3; the page offers all
   three choices.

Protocol versions: on protocol versions that allow server-initiated requests,
use `req.Session.Elicit`. On 2026-07-28 and later (where the SDK refuses that
inside a tool call), return `InputRequests` with `RequestState = stageID` and
handle the retry: read `InputResponses`, and continue the same state machine.
The stage ID is safe as request state because every service call checks the
actor against the staged creator. A retry whose stage has expired returns an
error asking the model to call the tool again.

Also: add `create_memory` to the tool list tests, mention it in
`serverInstructions` in one sentence ("when the user asks you to remember
something for their org, call create_memory"), and rerun
`integration/mcp-evals` as that file's comment requires.

### Share page (pear-pages)

Route `/ui/memory/share?id=<stageID>`.

```
┌──────────────────────────────────────────────┐
│  Habitat                                     │
│  Share this memory                           │
│  ┌────────────────────────────────────────┐  │
│  │ Q3 pricing decision                    │  │
│  │ We agreed to keep the Team tier at …   │  │
│  └────────────────────────────────────────┘  │
│  Who can see it?                             │
│   ( ) Everyone in Acme                       │
│   ( ) Private                                │
│   (•) Specific people                        │
│       [ Search members…               ▾ ]    │
│       ✕ Dana Kim   ✕ Sam Ortiz               │
│                                              │
│              [ Cancel ]  [ Save memory ]     │
└──────────────────────────────────────────────┘
```

- Requires a pear user session (see the session design). No session → run
  the first-party sign-in and come back. Session DID ≠ the draft's creator →
  an error page with no note content.
- Backing endpoints (same origin, session-authenticated, JSON):
  - `GET  /ui-api/memory/share?id=` → draft title/content, org name, the org's
    members (did, handle, display name, avatar), or 404 if expired/unknown,
    or "already saved".
  - `POST /ui-api/memory/share` `{id, audience}` → commits; 200 with the URI.
  - `POST /ui-api/memory/share/cancel` `{id}` → discards.
- After saving: a "Saved. You can close this tab and return to your
  assistant." state. Expired link: a plain "This link has expired; ask your
  assistant to save the memory again."
- State-changing endpoints need CSRF protection suitable for a
  `SameSite=Lax` session cookie (JSON content type + origin check is enough;
  builder's call).

### Search

Add `network.habitat.memory.note` to `searchconfig.DefaultCollections`. The
builder checks that the indexer extracts `title` and `content` for this
collection the way it does for `docs.markdown`, and that results respect
space read access for both the `self` space and per-memory spaces (expected
to already hold, since scoping is per space).

### App explorer

- Sidebar: "Memories" under the group items (Home, Files), route
  `/g/$org/memories`.
- Data: same mirror pattern as files/docs. The memory space type must be
  registered as a dedicated type in `server/index/indexer.ts`, or its notes
  fall into the docs catch-all sink. A new indexer domain for space
  type `network.habitat.memory.space` fills a `memories` table (uri, space,
  org, author, title, content, createdAt) and access rows derived the same
  way doc access is; reuse the docs access tables/queries if they are generic
  enough, otherwise add memory-specific ones (builder's call).
- Permission-aware listing, enforced in the server query (never in the
  client): a member sees a memory if it is in the org's `self` memory space,
  or they hold a relation on its space.
- Page:

```
Memories                                   [ Search memories… ]
[ All ] [ Shared with everyone ] [ Private & shared with me ]

 Q3 pricing decision                     Everyone · Dana · 2d ago
 We agreed to keep the Team tier at …

 Vendor contact for audits               3 people · You · 5d ago
 Reach Priya at …

 Reminder: renew SOC2 in March           Private · You · 1w ago
```

  Selecting a row opens the full note (markdown rendered), who can see it,
  and the client that wrote it. Read-only in v1.
  The search box filters the listed memories client-side by title/content
  (full search remains on the Search page).
- Empty state explains that assistants connected over MCP can save memories
  here.

## Decisions (answered 2026-12-10)

1. **No new scope.** Any token accepted at the org's MCP endpoint may call
   `create_memory`; connected clients get it without re-authorizing. The
   token's `space:` scopes (read-only for MCP clients) are not consulted for
   this write: the memory service is trusted code that checks org membership
   itself, and the user is asked through elicitation.
2. **The org can read private memories.** Per-memory spaces are org-owned,
   so an org credential can read them and the app mirrors their content.
   Other members cannot. The choice is labelled "Private" in the form, the
   share page and the app (not "Only me").

## Constraints

- Go conventions (`.claude/rules/go-conventions.md`), test-first with the
  go-tdd skill; TS conventions in `typescript/AGENTS.md`.
- keyval is for temporary state only: staged drafts and commit markers, with
  TTLs. Nothing durable goes there.
- `go-sdk` v1.9.0 is the MCP SDK; no upgrade assumed.

## Testing

- Memory service: each audience produces the right space, policy, relations
  and record; non-members cannot stage or commit; non-creators cannot commit,
  read status, or discard; double commit is idempotent; expired stage fails.
- MCP tool, against a real in-process server and client: no-elicitation
  client → private; form accept for each choice; decline/cancel → nothing
  written; URL path completes when the service commits; the
  `InputRequests`/`RequestState` path on the newest protocol version.
- Read access: a member outside the audience gets unauthorized from
  `get_record` and no hit from search.
- Share endpoints: no session → 401; wrong user → 403 with no draft content;
  member list only for the draft's org.
- App: listing query returns only permitted memories for a given viewer.
- Manual end-to-end pass with a real MCP client before calling it done.

## Left to the builder

- Package, endpoint and table names; exact tool result wording.
- Whether doc access tables are reused for memories.
- Order of work inside this project (suggested: lexicons → service → tool →
  share page → search → app).

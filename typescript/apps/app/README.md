# Habitat app

One app for working in a Habitat group. It combines and replaces three
earlier apps:

- **chalk**: collaborative docs (tiptap + Yjs over a Durable Object), with
  comment threads and sharing.
- **drop**: a shared bucket of uploaded files.
- **frontend**: the group's management plane: members and invites, roles
  and permissions, MCP servers, and the member's own connections.

Everything is scoped to a group, under `/g/$org/...`.

## Pages

| Sidebar section | Page                                                       | Route                 |
| --------------- | ---------------------------------------------------------- | --------------------- |
| Workspace       | Files (docs and uploads, list or grid, details panel)      | `/g/$org/files`       |
|                 | Doc editor                                                 | `/g/$org/docs/$docId` |
|                 | Search (group records plus connected MCP servers)          | `/g/$org/search`      |
|                 | Apps (deploy code, run it at its own URL)                  | `/g/$org/apps`        |
| Manage          | Members (roster, invites)                                  | `/g/$org/members`     |
|                 | Roles & access                                             | `/g/$org/roles`       |
|                 | MCP servers                                                | `/g/$org/mcp`         |
|                 | Connectors (only with `APP_CONNECTORS_URL`)                | `/g/$org/connectors`  |
|                 | Group settings (profile, your profile in the group, leave) | `/g/$org/settings`    |
| You             | Organizations (invites, connect/disconnect your groups)    | `/organizations`      |
|                 | Connections (account, authorized apps)                     | `/connections`        |
|                 | Create a group                                             | `/groups/new`         |

The sidebar shell is `src/components/shell/AppSidebar.tsx`; pages use the
`internal` design system (`internal/components/ui`).

## How the server talks to atproto

The app is a public atproto OAuth client of a Habitat instance (pear).
Members sign in at `/login` with their handle or work email; an admin
connects a group by running the same flow with the group's DID. Both
sessions (tokens + DPoP key) are sealed with `APP_CREDENTIALS_KEY` in D1,
and an encrypted `app_session` cookie names the member's DID.

**Four destinations, chosen by the caller** (`src/server/xrpc/client.ts`).
Every call is typed from the generated `api` and goes through
`@atproto/lex`'s `Client`:

- the member's own PDS: `xrpc.asUser(did).call(...)`, e.g. writing their
  confirmation in a group's members space;
- the group's PDS, with its one session: `xrpc.asGroup(org).call(...)`,
  e.g. writing a file record in the group's repo;
- the group host, through the member's PDS:
  `xrpc.asUser(did).proxyTo(groupHostService).call(...)`, e.g.
  `network.habitat.mcp.addServer`. The proxy target is always the host
  (`did:web:<APP_HABITAT_URL host>#atgrp`), never the group; the request
  names the group in its params or body. Calling a `network.habitat.*` or
  `org.atgrp.*` method as a user without `proxyTo` is a defect;
- the service that runs the groups' connectors, through the member's PDS:
  `callConnectors(did, ...)` (`src/server/connectors.ts`), which goes to
  `did:web:<APP_CONNECTORS_URL host>#habitat_connectors`. The service answers
  with facts, and the app writes the sentences (`src/lib/connectors.ts` and its
  neighbours).

**Two hosts** (`src/server/hosts/`). Every call as a session runs in a
Durable Object, so a DID's token is never refreshed concurrently:
`UserHost` per member, `GroupHost` per group. An unusable session comes
back as an ordinary XRPC error (`401 SessionUnavailable`).

**The stream is best effort.** `GroupHost` also follows the group's
`network.habitat.space.subscribe` stream (`hosts/groupStream.ts`). Any
request against the group calls `touch()`, which returns at once; the
stream catches up from pear's snapshot (or from scratch after a
`FutureCursor`), stays live while requests keep coming, and stops after
five idle minutes. Nothing waits on it: writes that should show at once
(`index/writes.ts`: `putRecordIndexed`, `deleteRecordIndexed`) make the
write, then wait up to 15 seconds for the stream to index it, and answer
`indexed: false` rather than failing when it doesn't.

**What is indexed into D1, and why.** Only what would take many calls to
read at request time: docs (state, markdown, info, comments, grants),
files and apps (a space each), and memberships (to list "my groups" and
to admit members). Not indexed: blobs, a group's roster and roles, its
profile; those are read live.

**Membership: checked on entry, enforced from the index**
(`src/server/group/gate.ts`). Opening a group (`enterOrg`) reads the
member's membership record as the group and makes their `memberships` row
match. Every other group-scoped call (`requireOrg`) admits from that row,
falling back to the `enterOrg` check once when there is none. A removed
member is refused once the stream indexes the removal, or when they next
open the group.

**The space-credential route** (`src/server/xrpc/credential.ts`) reads
with a credential the space's authority issues, instead of a session. It
is used in exactly four places: `listWriters`; the inviting groups'
invite records in a member's own inbox, read as the member; a blob in a
repo pear doesn't host (a member on an outside PDS); and reads of a group
the app holds no session for (membership bootstrap, names on the
Organizations page, the admin check before connecting).

## Apps

Members deploy code to their group from the Apps page, and it runs at
`https://<slug>-<key>.<APP_RUN_DOMAIN>/` in a
[Dynamic Worker](https://developers.cloudflare.com/dynamic-workers/)
(the `LOADER` binding; Workers Paid plan only).

- **Records**: each app is its own group space (type
  `network.habitat.apps`, readable by members) holding one
  `network.habitat.apps.app` record written by the group: name, slug,
  entrypoint, version, compatibility date, who deployed it, and the code
  bundle as a blob (`{"modules": {<path>: <source>}}`). Deploying a new
  version uploads a new blob and rewrites the record, through the group's
  stream, so it's live when the call returns. The `apps` table is the
  stream's mirror of those records (`src/server/apps/sink.ts`).
- **Running** (`src/server/apps/runner.ts`): `entry.ts` sends every
  request for the run domain to the runner, never to the Habitat app. The
  runner looks the app up by its host label, and starts its isolate with
  `LOADER.get(<record uri>@<record cid>, ...)`, reading the bundle from
  pear only on a cold start.
- **Sandbox**: no network (`globalOutbound: null`), no bindings except
  `env.HABITAT` (the app's name, version, group and URL), and a CPU limit
  per request. Each app has its own origin. Uploads are plain JS modules
  plus JSON and text files; TypeScript and npm dependencies must be bundled
  first.

## Server code and Effect

Server functions live in `src/server/fns/` (`auth`, `groups`, `manage`,
`docs`, `files`, `mcp`, `connectors`). Each one is an `Effect` run by `runEffect`
(`src/server/effect/run.ts`), which gives every call:

- **Services** (`src/server/effect/services.ts`, wired in `layers.ts`):
  `AppEnv`, `Database`, `Xrpc` and `GroupHosts` shared by the isolate;
  `OAuth`, `SpaceCredentials` and `GroupAccess` built afresh for each run.
- **Typed errors** (`src/server/effect/errors.ts`): `NotSignedIn`,
  `SessionExpired`, `HabitatError`, `NotAMember`, `OrgNotConnected`,
  `Forbidden`, `NotFound`, `BadRequest`, `ConnectorsError`. `runEffect` turns them into a
  redirect to `/login`, a cleared session when the member's own session
  expired, or an error with a message safe to show. Defects are logged with
  their full cause and shown as a generic failure.
- **Logging and tracing**: every call is a span and log span named after
  the function, annotated with the member's DID; expected failures log at
  debug or warning, unexpected ones at error. Logs are JSON in production
  (Workers observability) and pretty in dev.

Server routes (`/api/upload`, `/api/download`, `/ws/$docId`) use
`runHandler`, which answers with a JSON error and status instead of
throwing; background work uses `runBackground`.

## Local setup

Create `.dev.vars` with

```
APP_SESSION_SECRET=<32+ characters>
APP_CREDENTIALS_KEY=<openssl rand -base64 32>
APP_BASE_URL=https://app.local.habitat.network
APP_HABITAT_URL=https://pear.local.habitat.network
APP_RUN_DOMAIN=apps.local.habitat.network
```

and, to have the Connectors page, `APP_CONNECTORS_URL`, the origin of the
service that runs the connectors. Without it there is no such page. Then
`moon run app:dev` (port 5181; it applies D1 migrations locally first).

### Real atproto accounts

atproto OAuth makes the member's PDS fetch the app's client metadata, so
`localhost`-style origins only work for the `*.test` accounts that pear
itself hosts. To sign in with real accounts, expose the app with ngrok:

1. Start the tunnel: `docker compose --env-file dev.env --profile ngrok-app up -d ngrok-app`.
   With `NGROK_APP_DOMAIN` set in `dev.env` it uses that reserved domain (it
   must not be `NGROK_DOMAIN`, which is pear's); without it ngrok assigns a
   random `*.ngrok-free.app` URL, which changes whenever the tunnel restarts.
   Read it with
   `docker exec habitat-ngrok-app-1 wget -qO- http://127.0.0.1:4040/api/tunnels`.
2. Set `APP_PUBLIC_URL=https://<that host>` in `dev.env` and restart the app
   (`moon run app:dev`, which runs the compose `app` service and passes it on as
   `APP_BASE_URL`).
3. Check `https://<that host>/oauth/client-metadata.json` returns a `client_id`
   on that origin, then open the app at that URL. The session cookie is per
   origin, so use that URL for the whole session.

The tunnel's upstream defaults to the compose `app` service (`app:5173`). For an
app run on the host with `pnpm dev` (port 5181), set
`NGROK_APP_UPSTREAM=host.docker.internal:5181` in `dev.env` and
`APP_BASE_URL=<that URL>` in `.dev.vars` instead.

After changing `src/db/schema.ts`, run `pnpm db:generate`.

## Deploying

Create the D1 database (`wrangler d1 create app`, paste its id into
`wrangler.jsonc`), `wrangler secret put` the two secrets, apply migrations
(`wrangler d1 migrations apply app --remote`), then `pnpm deploy`.
`APP_BASE_URL`, `APP_HABITAT_URL` and `APP_RUN_DOMAIN` are `vars` in
`wrangler.jsonc`, as is `APP_CONNECTORS_URL`, which is empty for a deployment
without connectors. Apps need a wildcard DNS record and a Workers route for
`*.<APP_RUN_DOMAIN>/*` pointing at this Worker.
Optional: `VITE_POSTHOG_KEY` (the project's `phc_` key) and `VITE_POSTHOG_HOST`
(`https://eu.i.posthog.com` for an EU project; US is the default) turn on
PostHog. Vite inlines them at build time, so set them in the environment that
runs `pnpm deploy` (or in Workers Builds' build variables), not as wrangler
`vars`. The browser sends PostHog traffic to `/relay-7f3a` on the app's own
origin, which the Worker forwards to PostHog (`src/server/posthogProxy.ts`), so
tracker blockers don't drop it. A zone trace rule in `terraform/cloudflare`
keeps those requests out of traces. Session replay, heatmaps and exception
autocapture also need turning on in the PostHog project's settings.

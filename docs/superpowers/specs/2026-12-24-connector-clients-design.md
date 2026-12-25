# One OAuth client per connector

Status: built.
Part of the [external connectors design](./2026-12-15-external-connectors-design.md).

## Why

If all connectors shared the Habitat app's OAuth client, and one session per
group, the Gong connector's session could use Salesforce's credentials, pear
could not tell connectors apart, and adding one would mean authorizing them all
again.
Each connector should hold only what it needs, granted when an admin sets that
connector up.

## Goals

- Each connector is a client of its own at pear, and asks only for what it uses.
- An admin sets up one connector at a time.
- The app's own session can neither use a source's credentials nor write
  mirrored records.

Not goals: a Worker per connector, removing a connector, pausing one from pear,
new checks in pear, moving existing groups over (no connector is live).

## What an admin sees

On the Connectors page each connector is one entry with its state and a button:

| State         | Meaning                                                                  | Button          |
| ------------- | ------------------------------------------------------------------------ | --------------- |
| Not set up    | It has no session for the group that covers it                           | Set up          |
| No connection | It has a session, but no connection to its source is chosen              | Set up          |
| Not started   | It has its session, and its connection if it needs one, but does not run | Set up          |
| Running       | It syncs                                                                 | Authorize again |

The button goes to pear's group sign-in and consent, which names the client
("Habitat Salesforce connector") and lists only its permissions. The admin
connects or picks the source there and comes back to the page, where that
connector runs.

Back on the page, a notice says what went wrong, if anything did:

- **The admin's roles do not cover everything the connector asks for.** It does
  not start and its session is not stored, so it stays "Not set up".
- **It got no connection.** An admin who authorizes without connecting the
  source gets a session without the credential, so this too stays "Not set
  up". Pear answers the same when the admin's roles allow no use of the
  source, so the notice names both. The reference connector is "No connection"
  instead: members may share accounts of its source, and for such a source pear
  grants the credential without a connection.
- **It already ran, and the new session does not cover it.** It keeps its
  previous session.
- **It could not be started.** Its session is stored. If it already ran, it
  still runs. Otherwise its state depends on what failed: "No connection" when
  the connections could not be listed and none had been chosen before, and "Not
  started" when one had been, or it needs none (Notion and Salesforce read with
  members' connections). Setting it up again tries again.

A connector is also "No connection" when it is authorized and the new session
covers it but can use no working connection of the source: one whose source has
to be connected again does not count. A connector left without a connection
stops until it is set up with one.

Disconnecting the group from the app ends every connector's session and stops
the connectors: crons queue nothing for the group, and webhooks shared by many
groups no longer reach it. What was mirrored stays, with its readers. After the
group is connected again, each connector has to be set up again.

Members connect and share their own Notion and Salesforce accounts as today.

## What each client may do

- **Its source:** `credential:<provider>` with the actions in the catalog.
- **Its spaces:** read, write and manage the space types under
  `network.habitat.connector.<id>`, as a permission set,
  `network.habitat.connector.<id>.auth`. A set may name only what is under its
  own namespace, so the rest are plain scopes.
- **Who the members are:** read `org.atgrp.members` and
  `network.habitat.metadata`, to link source accounts by email and to give the
  identity space its readers.
- **Relations:** GitHub, Drive, Notion and Gong keep some mirrored items in
  relationspaces, so they also call `network.habitat.relationship`'s
  `listRelations`, `setUserRelation`, `setSpaceRelation` and `deleteRelation`.
  These methods are not limited to a space type by their scope, but pear checks
  that the session may manage the space they change.

The app's group client asks for no credential scope, and
`network.habitat.authGroup` names nothing of the connectors. It reads all of the
group's spaces, so mirrored records show and are searched. Members' own
sessions can read them too.

## How it works

- **Client ID.** `<app>/oauth/connectors/<id>/client-metadata.json`, served for
  every connector in the catalog, enabled or not. Pear reads it again when a
  session is refreshed, so a connector taken out of `APP_CONNECTORS` must keep
  it: without it, readers would freeze where they are.
- **Callback.** The app's `/oauth/callback`, for all. The pending request, which
  the app stores sealed, says which connector began it, and so which client
  completes it. The new session is stored only once it is checked: the same
  member is signed in and still may configure connectors, the session is the
  group's, and it covers the connector.
- **Session.** One per group and connector, in the same table, under the
  namespace `connector:<id>`. The connector's own group object holds it and
  makes its calls, as `GroupHost` does for the app, so its refresh tokens are
  used from one place.
- **A session that is over** is forgotten: pear refused to refresh it for good
  (`invalid_grant`, `invalid_scope`, or `invalid_request`, its answer once its
  `oauth_server_secret` has changed), the account's identity now names another
  authorization server, or it cannot be opened. A connector's does not disconnect
  the group; the group's own does, so that an admin can connect it again. The
  connector answers 401 `SessionUnavailable` to itself, which changes no readers,
  and its state becomes "Not set up".
- **A session that cannot be restored for now** is kept: pear does not answer,
  fails (5xx), or answers `invalid_client`, as it also does when it cannot read
  the client's metadata from the app. The connector's call fails as one that got
  no answer, so its queues retry it, and its state stays. Members' and groups'
  own sessions work the same way: an outage signs no one out and disconnects no
  group.
- **Covered.** Pear leaves a requested scope as written when the admin can grant
  all of it, and narrows it otherwise. So a session covers a connector when each
  scope it asked for is there as written; for credentials, when each action is,
  since picking connections rewrites that scope.
- **Admins who leave.** Pear checks each session against the roles of the admin
  who authorized it. If they leave, only the connectors they set up stop, and
  another admin authorizes those again.
- **Return from pear's connection page.** It still uses the app's own client,
  which the group has approved already.

## Deploying

- **Pear before the app.** The permission sets are built into pear. A pear
  without a connector's set drops that scope from the grant, and the admin wrongly
  reads that their roles do not cover everything.
- **Pear must reach the app** at `/oauth/connectors/<id>/client-metadata.json`,
  for each sign-in and each refresh.
- **Groups connected from an earlier build of this branch must reconnect.** Their
  own session holds credential scopes that the app no longer registers, so pear
  refuses its refresh with `invalid_scope`.
- **Taking a scope out of `connectorClientScope` ends that connector's
  sessions** the same way, at their next refresh, and an admin has to set it up
  again.

## Approaches

1. **A client per connector, in the app's Worker (chosen).** Pear limits each
   session. The sessions are still stored together, so a serious bug in the app
   could reach them all.
2. **A client and a Worker per connector.** Also separates them inside the app,
   and gives each its own deploys and limits, but there are seven more things to
   run. The client per connector makes this easier later.
3. **One client, a session per connector.** Less to build, but pear would still
   see one app, and that app would be registered for every scope.

## Risks

- Pear cannot revoke tokens it has issued. When a session is replaced, refused
  or ended by a disconnect, the app forgets it, but its tokens work until they
  expire.
- An admin who sets up five connectors goes through pear five times. Signed in,
  each is two or three clicks.
- A connector that starts using a new space type or method must have it in its
  set, or pear refuses it. A test compares each set with the connector's space
  types.

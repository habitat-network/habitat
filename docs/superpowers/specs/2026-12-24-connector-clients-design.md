# One OAuth client per connector

Status: design agreed in conversation on 2026-12-24, for review.
Replaces, in the [external connectors design](./2026-12-15-external-connectors-design.md),
what it says about first-party connectors running on the app's one group
session ("What this changes for first-party connectors in the Habitat app"
and the second paragraph of "Runtime for first-party connectors").

## Why

All connectors share the Habitat app's OAuth client today, and one session per
group. So the Gong connector's session can use Salesforce's credentials, pear
cannot tell connectors apart, and adding one means authorizing them all again.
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

| State         | Meaning                                    | Button          |
| ------------- | ------------------------------------------ | --------------- |
| Not set up    | It has no session for the group            | Set up          |
| No connection | It has a session, but no source was picked | Set up          |
| Running       | It syncs                                   | Authorize again |

The button goes to pear's group sign-in and consent, which names the client
("Habitat Salesforce connector") and lists only its permissions. The admin
connects or picks the source there and comes back to the page, where that
connector runs. "Authorize connectors" goes.

If the admin's roles do not cover everything the connector asks for, it does not
start, and the page says so. If it already ran, it keeps its previous session
and the page says that instead.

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

The app's group client loses the credential scopes and every connector entry of
`network.habitat.authGroup`. It keeps reading all of the group's spaces, so
mirrored records still show and are searched. Members' own sessions keep their
read access to them too.

## How it works

- **Client ID.** `<app>/oauth/connectors/<id>/client-metadata.json`, served for
  every connector in the catalog, enabled or not. Pear reads it again when a
  session is refreshed, so a connector taken out of `APP_CONNECTORS` must keep
  it: without it, readers would freeze where they are.
- **Callback.** The app's `/oauth/callback`, for all. The pending request, which
  the app stores sealed, says which connector began it, and so which client
  completes it.
- **Session.** One per group and connector, in the same table, under the
  namespace `connector:<id>`. The connector's own group object holds it and
  makes its calls, as `GroupHost` does for the app, so its refresh tokens are
  used from one place.
- **A session that cannot be restored** is forgotten, as today, but that no
  longer disconnects the group. The connector answers 401 `SessionUnavailable`
  to itself, which changes no readers, and its state becomes "Not set up".
- **Covered.** Pear leaves a requested scope as written when the admin can grant
  all of it, and narrows it otherwise. So a session covers a connector when each
  scope it asked for is there as written; for credentials, when each action is,
  since picking connections rewrites that scope.
- **Admins who leave.** Pear checks each session against the roles of the admin
  who authorized it. If they leave, only the connectors they set up stop, and
  another admin authorizes those again.
- **Return from pear's connection page.** It still uses the app's own client,
  which the group has approved already.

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

- An admin who sets up five connectors goes through pear five times. Signed in,
  each is two or three clicks.
- A connector that starts using a new space type or method must have it in its
  set, or pear refuses it. A test compares each set with the connector's space
  types.

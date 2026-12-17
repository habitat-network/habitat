import type { DidString, SpaceRefString } from "@atproto/syntax";
import { org as atgrpLex } from "api";
import { Clock, Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { ensureInbox } from "./writes";

// The invites in a member's inbox. Kept out of ../fns/groups.ts because a
// server-fn module's other exports stay in the client bundle.

// InboxInviteView is one invite as the inbox holds it: the group that sent
// it and the record's key, which joining redeems.
export interface InboxInviteView {
  id: string;
  org: string;
  createdAt: string;
  invite: string;
}

// listInboxInvites reads the invites in the member's org.atgrp inbox: each
// group that wrote one has a repo there. It creates the inbox first if the
// member has none yet, so groups can invite them from then on.
//
// The inbox lives on the member's own PDS (pear, for a member it hosts), and
// each group's repo in it at the group's host, so this reads both directly
// with a space credential for the inbox: the writers from the PDS, then each
// group's ops from its host.
export const listInboxInvites = Effect.fn("listInboxInvites")(function* (
  did: DidString,
) {
  yield* ensureInbox(did);
  const space = atgrp.inboxSpace(did);
  const now = yield* Clock.currentTimeMillis;
  const invites = yield* listInboxRecords(did, space);
  return invites
    .filter(({ value }) => {
      const expires = value.expiresAt;
      return typeof expires !== "string" || Date.parse(expires) > now;
    })
    .map(({ org, rkey, value }): InboxInviteView => ({
      id: `${space}/${org}/${atgrp.INVITE_COLLECTION}/${rkey}`,
      org,
      createdAt: typeof value.createdAt === "string" ? value.createdAt : "",
      invite: rkey,
    }));
});

interface InboxInvite {
  org: string;
  rkey: string;
  value: Record<string, unknown>;
}

// listInboxRecords lists the invites in the member's inbox: the writers from
// the PDS, then each group's current invite records from its host.
//
// A group whose records can't be read is skipped, so it doesn't hide the
// other groups' invites: a group stays a writer in the inbox after it is
// deleted, and its DID then no longer resolves.
const listInboxRecords = Effect.fn("listInboxRecords")(function* (
  did: DidString,
  space: SpaceRefString,
) {
  // The group can't read the member's inbox, so both reads are the
  // member's, with their space credential.
  const reads = (yield* SpaceCredentials).asUser(did);
  const writers = yield* reads.listWriters(space);
  const groups = writers.flatMap((r) =>
    "data" in r && r.repo !== did ? [r.repo as DidString] : [],
  );
  const perGroup = yield* Effect.forEach(
    groups,
    (org) =>
      reads
        .records(org)
        .list(atgrpLex.atgrp.invite.main, space)
        .pipe(
          Effect.map((records) =>
            records.map((r): InboxInvite => ({
              org,
              rkey: r.rkey,
              value: r.value as Record<string, unknown>,
            })),
          ),
          Effect.catchTag("HabitatError", (e) =>
            Effect.logWarning("skipping a group's inbox invites", {
              org,
              error: e,
            }).pipe(Effect.as([] as InboxInvite[])),
          ),
        ),
    { concurrency: "unbounded" },
  );
  return perGroup.flat();
});

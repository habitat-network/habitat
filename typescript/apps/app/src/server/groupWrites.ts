import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { asManager, Habitat } from "./effect/services";
import { viaGroup } from "./groups";

// Writes to an org.atgrp group. The group's own records (its about, roles,
// memberships, and the invites it sends) are written as the group, through
// the group session the managing member authorized: pear narrows that
// session to the member's roles and checks every write again. A member's
// own records (their confirmation, their inbox) are written as the member.

// putGroupRecord creates or replaces one of the group's records.
export const putGroupRecord = Effect.fn("putGroupRecord")(function* (
  member: string,
  org: string,
  space: string,
  collection: string,
  rkey: string,
  record: Record<string, unknown>,
) {
  const habitat = yield* asManager(member, org);
  yield* habitat.call(org, "com.atproto.space.putRecord", "POST", {
    space,
    repo: org,
    collection,
    rkey,
    record: { $type: collection, ...record },
  });
});

// createGroupRecord creates one of the group's records under a key pear
// picks, and returns that key.
export const createGroupRecord = Effect.fn("createGroupRecord")(function* (
  member: string,
  org: string,
  space: string,
  collection: string,
  record: Record<string, unknown>,
) {
  const habitat = yield* asManager(member, org);
  const { uri } = yield* habitat.call<{ uri: string }>(
    org,
    "com.atproto.space.createRecord",
    "POST",
    { space, repo: org, collection, record: { $type: collection, ...record } },
  );
  return uri.split("/").pop() ?? "";
});

// deleteGroupRecord deletes one of the group's records. A record that's
// already gone is the outcome asked for.
export const deleteGroupRecord = Effect.fn("deleteGroupRecord")(function* (
  member: string,
  org: string,
  space: string,
  collection: string,
  rkey: string,
) {
  const habitat = yield* asManager(member, org);
  yield* habitat
    .call(org, "com.atproto.space.deleteRecord", "POST", {
      space,
      repo: org,
      collection,
      rkey,
    })
    .pipe(
      Effect.catchTag("HabitatError", (e) =>
        e.error === "RecordNotFound" ? Effect.void : Effect.fail(e),
      ),
    );
});

// clearGroupRecords deletes every record the group holds in a space it can't
// read, such as an invitee's inbox: this revokes the group's invite there
// without knowing its key. Nothing there is already the outcome asked for.
export const clearGroupRecords = Effect.fn("clearGroupRecords")(function* (
  member: string,
  org: string,
  space: string,
) {
  const habitat = yield* asManager(member, org);
  yield* habitat
    .call(org, "com.atproto.space.clearRecords", "POST", { space, repo: org })
    .pipe(
      Effect.catchTag("HabitatError", (e) =>
        e.error === "SpaceNotFound" ? Effect.void : Effect.fail(e),
      ),
    );
});

// ensureInbox creates the member's org.atgrp inbox, where groups write their
// invites: anyone may write to it and only the member may read it. One that
// already exists is left as it is.
export const ensureInbox = Effect.fn("ensureInbox")(function* (did: string) {
  const habitat = yield* Habitat;
  yield* habitat
    .call(did, "com.atproto.space.createSpace", "POST", {
      spaceType: atgrp.INBOX_SPACE_TYPE,
      skey: "self",
      policy: { $type: "com.atproto.memberspace.policy", publicWrite: true },
    })
    .pipe(
      Effect.catchTag("HabitatError", (e) =>
        e.error === "SpaceAlreadyExists" ? Effect.void : Effect.fail(e),
      ),
    );
});

// confirm writes the member's confirmation of their membership in org, which
// puts them on its roster.
export const confirm = Effect.fn("confirm")(function* (
  did: string,
  org: string,
) {
  const habitat = yield* Habitat;
  yield* habitat.call(did, "com.atproto.space.putRecord", "POST", {
    space: atgrp.membersSpace(org),
    repo: did,
    collection: atgrp.CONFIRMATION_COLLECTION,
    rkey: "self",
    record: {
      $type: atgrp.CONFIRMATION_COLLECTION,
      createdAt: new Date().toISOString(),
    },
  });
});

// unconfirm deletes the member's confirmation, the member's half of leaving.
export const unconfirm = Effect.fn("unconfirm")(function* (
  did: string,
  org: string,
) {
  const habitat = yield* Habitat;
  yield* habitat
    .call(did, "com.atproto.space.deleteRecord", "POST", {
      space: atgrp.membersSpace(org),
      repo: did,
      collection: atgrp.CONFIRMATION_COLLECTION,
      rkey: "self",
    })
    .pipe(
      Effect.catchTag("HabitatError", (e) =>
        e.error === "RecordNotFound" ? Effect.void : Effect.fail(e),
      ),
    );
});

// joinAtgrp redeems an invite in the member's inbox (org.atgrp.requestJoin,
// which pear answers with service auth) and confirms the membership it
// creates.
export const joinAtgrp = Effect.fn("joinAtgrp")(function* (
  did: string,
  org: string,
  inviteRkey: string,
) {
  const habitat = yield* Habitat;
  const invite = `${atgrp.inboxSpace(did)}/${org}/${atgrp.INVITE_COLLECTION}/${inviteRkey}`;
  yield* habitat.call(
    did,
    "org.atgrp.requestJoin",
    "POST",
    { group: org, invite },
    viaGroup(org),
  );
  yield* confirm(did, org);
});

// leaveAtgrp deletes the member's membership (org.atgrp.leaveGroup), then
// their confirmation.
export const leaveAtgrp = Effect.fn("leaveAtgrp")(function* (
  did: string,
  org: string,
) {
  const habitat = yield* Habitat;
  yield* habitat.call(
    did,
    "org.atgrp.leaveGroup",
    "POST",
    { group: org },
    viaGroup(org),
  );
  yield* unconfirm(did, org);
});

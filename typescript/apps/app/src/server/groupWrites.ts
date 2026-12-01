import type { l } from "@atproto/lex";
import {
  currentDatetimeString,
  SpaceRef,
  type DidString,
  type SpaceRefString,
} from "@atproto/syntax";
import * as api from "api";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { asManager, Habitat } from "./effect/services";
import { viaGroup } from "./groups";
import { spaceRepo, unless } from "./pear/spaceRepo";

// Writes to an org.atgrp group. The group's own records (its about, roles,
// memberships, and the invites it sends) are written as the group, through
// the group session the managing member authorized: pear narrows that
// session to the member's roles and checks every write again. A member's
// own records (their confirmation, their inbox) are written as the member.

// groupRepo is the group's own repo, written through the group session
// member authorized.
const groupRepo = (member: DidString, org: DidString) =>
  asManager(member, org).pipe(Effect.map((h) => spaceRepo(h, org)));

// putGroupRecord creates or replaces one of the group's records.
export const putGroupRecord = Effect.fn("putGroupRecord")(function* <
  R extends l.RecordSchema,
>(
  member: DidString,
  org: DidString,
  space: SpaceRefString,
  schema: R,
  rkey: string,
  value: Omit<l.InferInput<R>, "$type">,
) {
  const repo = yield* groupRepo(member, org);
  yield* repo.put(schema, { space, rkey }, value);
});

// writeInvite writes the group's invite into invitee's inbox, under a key
// pear picks.
export const writeInvite = Effect.fn("writeInvite")(function* (
  member: DidString,
  org: DidString,
  invitee: string,
) {
  const repo = yield* groupRepo(member, org);
  yield* repo.create(api.org.atgrp.invite.main, atgrp.inboxSpace(invitee), {
    createdAt: currentDatetimeString(),
  });
});

// deleteGroupRecord deletes one of the group's records. A record that's
// already gone is the outcome asked for.
export const deleteGroupRecord = Effect.fn("deleteGroupRecord")(function* (
  member: DidString,
  org: DidString,
  space: SpaceRefString,
  schema: l.RecordSchema,
  rkey: string,
) {
  const repo = yield* groupRepo(member, org);
  yield* repo.delete(schema, { space, rkey }).pipe(unless("RecordNotFound"));
});

// clearGroupRecords deletes every record the group holds in a space it can't
// read, such as an invitee's inbox: this revokes the group's invite there
// without knowing its key. Nothing there is already the outcome asked for.
export const clearGroupRecords = Effect.fn("clearGroupRecords")(function* (
  member: DidString,
  org: DidString,
  space: SpaceRefString,
) {
  const repo = yield* groupRepo(member, org);
  yield* repo.clear(space).pipe(unless("SpaceNotFound"));
});

// ensureInbox creates the member's org.atgrp inbox, where groups write their
// invites: anyone may write to it and only the member may read it. One that
// already exists is left as it is.
export const ensureInbox = Effect.fn("ensureInbox")(function* (did: DidString) {
  yield* spaceRepo(yield* Habitat, did)
    .createSpace(
      atgrp.INBOX_SPACE_TYPE,
      { $type: "com.atproto.memberspace.policy", publicWrite: true },
      "self",
    )
    .pipe(unless("SpaceAlreadyExists"));
});

// confirm writes the member's confirmation of their membership in org, which
// puts them on its roster.
export const confirm = Effect.fn("confirm")(function* (
  did: DidString,
  org: string,
) {
  yield* spaceRepo(yield* Habitat, did).put(
    api.org.atgrp.confirmation.main,
    { space: atgrp.membersSpace(org), rkey: "self" },
    { createdAt: currentDatetimeString() },
  );
});

// unconfirm deletes the member's confirmation, the member's half of leaving.
export const unconfirm = Effect.fn("unconfirm")(function* (
  did: DidString,
  org: string,
) {
  yield* spaceRepo(yield* Habitat, did)
    .delete(api.org.atgrp.confirmation.main, {
      space: atgrp.membersSpace(org),
      rkey: "self",
    })
    .pipe(unless("RecordNotFound"));
});

// joinAtgrp redeems an invite in the member's inbox (org.atgrp.requestJoin,
// which pear answers with service auth) and confirms the membership it
// creates.
export const joinAtgrp = Effect.fn("joinAtgrp")(function* (
  did: DidString,
  org: DidString,
  inviteRkey: string,
) {
  const habitat = yield* Habitat;
  const invite = SpaceRef.parse(atgrp.inboxSpace(did)).recordUri(
    org,
    api.org.atgrp.invite.$nsid,
    inviteRkey,
  );
  yield* habitat.xrpc(
    did,
    api.org.atgrp.requestJoin.main,
    { body: { group: org, invite: invite.toString() } },
    viaGroup(org),
  );
  yield* confirm(did, org);
});

// leaveAtgrp deletes the member's membership (org.atgrp.leaveGroup), then
// their confirmation.
export const leaveAtgrp = Effect.fn("leaveAtgrp")(function* (
  did: DidString,
  org: DidString,
) {
  const habitat = yield* Habitat;
  yield* habitat.xrpc(
    did,
    api.org.atgrp.leaveGroup.main,
    { body: { group: org } },
    viaGroup(org),
  );
  yield* unconfirm(did, org);
});

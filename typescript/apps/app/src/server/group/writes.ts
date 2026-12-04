import type { l } from "@atproto/lex";
import {
  currentDatetimeString,
  SpaceRef,
  type DidString,
  type NsidString,
  type SpaceRefString,
} from "@atproto/syntax";
import * as api from "api";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { Xrpc } from "@/server/xrpc/client";
import { createSpace, spaceRecords, unless } from "@/server/xrpc/records";
import { groupHostService } from "@/server/xrpc/routes";

// Writes to an org.atgrp group. The group's own records (its about, roles,
// memberships, and the invites it sends) are written as the group, through
// its one session in this app, which an admin connected. That session
// serves every member, so a caller checks first that the member asking may
// make the write (see ./access.ts); pear checks it again against the
// connecting admin's roles. A member's own records (their confirmation,
// their inbox) are written as the member. Joining and leaving are the group
// host's own methods, proxied there by the member's PDS.

// groupRepo is the group's own repo, written through its session.
const groupRepo = (org: DidString) =>
  Xrpc.useSync((xrpc) => spaceRecords(xrpc.asGroup(org)));

// memberRepo is the member's own repo, written through their session.
const memberRepo = (did: DidString) =>
  Xrpc.useSync((xrpc) => spaceRecords(xrpc.asUser(did)));

// putGroupRecord creates or replaces one of the group's records.
export const putGroupRecord = Effect.fn("putGroupRecord")(function* <
  R extends l.RecordSchema,
>(
  org: DidString,
  space: SpaceRefString,
  schema: R,
  rkey: string,
  value: Omit<l.InferInput<R>, "$type">,
) {
  const repo = yield* groupRepo(org);
  yield* repo.put(schema, { space, rkey }, value);
});

// writeInvite writes the group's invite into invitee's inbox, under a key
// pear picks. The group can write there but never read it back.
export const writeInvite = Effect.fn("writeInvite")(function* (
  org: DidString,
  invitee: string,
) {
  const repo = yield* groupRepo(org);
  yield* repo.create(api.org.atgrp.invite.main, atgrp.inboxSpace(invitee), {
    createdAt: currentDatetimeString(),
  });
});

// deleteGroupRecord deletes one of the group's records. A record that's
// already gone is the outcome asked for.
export const deleteGroupRecord = Effect.fn("deleteGroupRecord")(function* (
  org: DidString,
  space: SpaceRefString,
  schema: { readonly $type: NsidString },
  rkey: string,
) {
  const repo = yield* groupRepo(org);
  yield* repo.delete(schema, { space, rkey });
});

// clearGroupRecords deletes every record the group holds in a space it can't
// read, such as an invitee's inbox: this revokes the group's invite there
// without knowing its key. Nothing there is already the outcome asked for.
export const clearGroupRecords = Effect.fn("clearGroupRecords")(function* (
  org: DidString,
  space: SpaceRefString,
) {
  const repo = yield* groupRepo(org);
  yield* repo.clear(space);
});

// createGroupSpace creates a space of spaceType owned by org, with the
// group's own session. Its policy grants the group's member role read.
export const createGroupSpace = Effect.fn("createGroupSpace")(function* (
  org: DidString,
  spaceType: NsidString,
) {
  const xrpc = yield* Xrpc;
  return yield* createSpace(xrpc.asGroup(org), spaceType, {
    $type: "org.atgrp.policy",
    grants: [{ role: atgrp.MEMBER_ROLE, read: true }],
  });
});

// groupMembersSpace is the space whose readers are everyone in the group:
// naming it as a spaceRelation's subject, with subjectRole reader, shares a
// space with the whole group (see internal/perms CheckUserHasSpaceRole).
export function groupMembersSpace(org: string): SpaceRefString {
  return atgrp.membersSpace(org);
}

// ensureInbox creates the member's org.atgrp inbox, where groups write their
// invites: anyone may write to it and only the member may read it. One that
// already exists is left as it is.
export const ensureInbox = Effect.fn("ensureInbox")(function* (did: DidString) {
  const xrpc = yield* Xrpc;
  yield* createSpace(
    xrpc.asUser(did),
    atgrp.INBOX_SPACE_TYPE,
    { $type: "com.atproto.memberspace.policy", publicWrite: true },
    "self",
  ).pipe(Effect.asVoid, unless("SpaceAlreadyExists"));
});

// confirm writes the member's confirmation of their membership in org, which
// puts them on its roster.
export const confirm = Effect.fn("confirm")(function* (
  did: DidString,
  org: string,
) {
  const repo = yield* memberRepo(did);
  yield* repo.put(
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
  const repo = yield* memberRepo(did);
  yield* repo.delete(api.org.atgrp.confirmation.main, {
    space: atgrp.membersSpace(org),
    rkey: "self",
  });
});

// joinGroup redeems an invite in the member's inbox (org.atgrp.requestJoin,
// served by the group host) and confirms the membership it creates.
export const joinGroup = Effect.fn("joinGroup")(function* (
  did: DidString,
  org: DidString,
  inviteRkey: string,
) {
  const xrpc = yield* Xrpc;
  const host = yield* groupHostService;
  const invite = SpaceRef.parse(atgrp.inboxSpace(did)).recordUri(
    org,
    api.org.atgrp.invite.$nsid,
    inviteRkey,
  );
  yield* xrpc
    .asUser(did)
    .proxyTo(host)
    .call(api.org.atgrp.requestJoin.main, {
      body: { group: org, invite: invite.toString() },
    });
  yield* confirm(did, org);
});

// leaveGroup deletes the member's membership (org.atgrp.leaveGroup, served
// by the group host), then their confirmation.
export const leaveGroup = Effect.fn("leaveGroup")(function* (
  did: DidString,
  org: DidString,
) {
  const xrpc = yield* Xrpc;
  const host = yield* groupHostService;
  yield* xrpc
    .asUser(did)
    .proxyTo(host)
    .call(api.org.atgrp.leaveGroup.main, { body: { group: org } });
  yield* unconfirm(did, org);
});

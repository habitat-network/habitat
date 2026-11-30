import type { DidString, NsidString, SpaceRefString } from "@atproto/syntax";
import { community } from "api";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { Habitat } from "./effect/services";
import { type GroupKind, membersSpace } from "./groups";

// The spaces the app creates for a group: one per uploaded file and one per
// deployed app, owned by the group and readable by all its members, and the
// members space that a doc is shared with when it's shared with the whole
// group.

// createGroupSpace creates a space of spaceType owned by org, readable by
// every member, with the group's own session. An org.atgrp group's space
// grants its member role read; a legacy group's names its member role on the
// space's access record.
export const createGroupSpace = Effect.fn("createGroupSpace")(function* (
  org: string,
  kind: GroupKind,
  spaceType: NsidString,
) {
  const habitat = yield* Habitat;
  if (kind === "atgrp") {
    const { space } = yield* habitat.call<{ space: string }>(
      org,
      "com.atproto.space.createSpace",
      "POST",
      {
        spaceType,
        policy: {
          $type: "org.atgrp.policy",
          grants: [{ role: atgrp.MEMBER_ROLE, read: true }],
        },
      },
    );
    return space as SpaceRefString;
  }
  const { uri } = yield* habitat.xrpc(
    org,
    community.opensocial.createSpace.main,
    {
      body: {
        org: org as DidString,
        type: spaceType,
        roles: [LEGACY_MEMBER_ROLE],
      },
    },
  );
  return uri as SpaceRefString;
});

// The opensocial role every legacy group member holds (internal/opensocial's
// MemberRoleRkey).
const LEGACY_MEMBER_ROLE = "member";

// groupMembersSpace is the space whose readers are everyone in the group:
// naming it as a spaceRelation's subject, with subjectRole reader, shares a
// space with the whole group (see internal/perms CheckUserHasSpaceRole).
export function groupMembersSpace(org: string, kind: GroupKind): string {
  return kind === "atgrp" ? atgrp.membersSpace(org) : membersSpace(org);
}

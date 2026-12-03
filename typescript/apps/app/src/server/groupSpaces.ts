import type { DidString, NsidString, SpaceRefString } from "@atproto/syntax";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { Habitat } from "./effect/services";
import { spaceRepo } from "./pear/spaceRepo";

// The spaces the app creates for a group: one per uploaded file and one per
// deployed app, owned by the group and readable by all its members, and the
// members space that a doc is shared with when it's shared with the whole
// group.

// createGroupSpace creates a space of spaceType owned by org, as the group
// through the member's session of it. Its policy grants the group's member role read.
export const createGroupSpace = Effect.fn("createGroupSpace")(function* (
  org: DidString,
  spaceType: NsidString,
) {
  return yield* spaceRepo(yield* Habitat, org).createSpace(spaceType, {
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

import { env } from "cloudflare:workers";
import { Effect, Exit, Layer } from "effect";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { getDb, isConnectedOrg, upsertConnectedOrg } from "@/db";
import { connectedOrgs } from "@/db/schema";
import { Forbidden } from "@/server/effect/errors";
import { Database, OAuth } from "@/server/effect/services";
import { GroupSnapshots } from "@/server/groupSnapshot";
import { disconnectGroup, requireGroupAdmin } from "@/server/groups";
import * as atgrp from "internal/atgrp";
import { fakeSpaceReads } from "./fakeSpaceReads";
import { seedMemberships } from "./seedMemberships";

const ORG = "did:web:org.example";
const CONNECTOR = "did:plc:connector";
const ADMIN = "did:plc:admin";
const MEMBER = "did:plc:member";
const MANAGER = "did:plc:manager";

// The group's roles: pear's built-in admin and member, and a role that
// manages members (assigning roles, inviting) but holds no space grants.
const ROLES = [
  {
    rkey: "admin",
    value: {
      displayName: "Admin",
      canAssign: ["*"],
      permissions: [
        "space:*?collection=*&manage=create&manage=update&manage=delete",
        "include:org.atgrp.authManageMembers",
      ],
    },
  },
  { rkey: "member", value: { displayName: "Member", default: true } },
  {
    rkey: "manager",
    value: {
      displayName: "Manager",
      permissions: [
        "space:org.atgrp.members?collection=org.atgrp.membership&action=update",
      ],
    },
  },
];

// The connector has since lost the admin role.
const MEMBERSHIPS = [
  { rkey: CONNECTOR, value: { roles: ["member"] } },
  { rkey: ADMIN, value: { roles: ["admin", "member"] } },
  { rkey: MEMBER, value: { roles: ["member"] } },
  { rkey: MANAGER, value: { roles: ["manager", "member"] } },
];

// The roster comes from D1, where the group's stream syncs it.
beforeEach(() => seedMemberships(ORG, MEMBERSHIPS));

const revoked: string[] = [];
const oauth = {
  revoke: vi.fn(async (did: string) => void revoked.push(`group:${did}`)),
};

function run<A, E>(effect: Effect.Effect<A, E, any>) {
  const layer = GroupSnapshots.layer.pipe(
    Layer.provide(
      fakeSpaceReads({
        listRecords: (_did, _space, _repo, collection) =>
          Effect.succeed(
            collection === atgrp.ROLE_COLLECTION
              ? ROLES
              : collection === atgrp.MEMBERSHIP_COLLECTION
                ? MEMBERSHIPS
                : [],
          ),
      }),
    ),
  );
  return Effect.runPromiseExit(
    effect.pipe(
      Effect.provide(layer),
      Effect.provideService(Database, getDb(env)),
      Effect.provideService(OAuth, oauth as never),
    ) as Effect.Effect<A, E, never>,
  );
}

function isForbidden(exit: Exit.Exit<unknown, unknown>) {
  return (
    Exit.isFailure(exit) &&
    JSON.stringify(exit).includes(new Forbidden({ message: "" })._tag)
  );
}

describe("connecting a group", () => {
  it("is refused for a plain member", async () => {
    const exit = await run(requireGroupAdmin(MEMBER, ORG, "no"));
    expect(isForbidden(exit)).toBe(true);
  });

  it("is refused for a member who manages members but isn't an admin", async () => {
    const exit = await run(requireGroupAdmin(MANAGER, ORG, "no"));
    expect(isForbidden(exit)).toBe(true);
  });

  it("is allowed for an admin", async () => {
    const exit = await run(requireGroupAdmin(ADMIN, ORG, "no"));
    expect(Exit.isSuccess(exit)).toBe(true);
  });
});

describe("disconnecting a group", () => {
  const db = getDb(env);
  beforeEach(async () => {
    revoked.length = 0;
    await db.delete(connectedOrgs);
    await upsertConnectedOrg(db, {
      orgDid: ORG,
      name: "Org",
      connectedBy: CONNECTOR,
    });
  });

  it("is allowed for an admin who didn't connect it", async () => {
    const exit = await run(disconnectGroup(ADMIN, ORG));
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(await isConnectedOrg(db, ORG)).toBe(false);
    expect(revoked).toContain(`group:${ORG}`);
  });

  it("is refused for a plain member, and leaves the group connected", async () => {
    const exit = await run(disconnectGroup(MEMBER, ORG));
    expect(isForbidden(exit)).toBe(true);
    expect(await isConnectedOrg(db, ORG)).toBe(true);
    expect(revoked).toEqual([]);
  });

  it("is refused for the member who connected it once they're no longer an admin", async () => {
    const exit = await run(disconnectGroup(CONNECTOR, ORG));
    expect(isForbidden(exit)).toBe(true);
    expect(await isConnectedOrg(db, ORG)).toBe(true);
  });
});

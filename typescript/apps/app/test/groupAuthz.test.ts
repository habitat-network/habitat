import { env } from "cloudflare:workers";
import { Cause, Effect, Exit, Layer } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import { getDb } from "@/db";
import { Forbidden } from "@/server/effect/errors";
import { Database } from "@/server/effect/services";
import {
  groupAccess,
  requireAssignable,
  requireCan,
  requireCanAssignEntries,
} from "@/server/groupAuthz";
import { GroupSnapshots } from "@/server/groupSnapshot";
import * as atgrp from "internal/atgrp";
import { fakeSpaceReads } from "./fakeSpaceReads";
import { seedMemberships } from "./seedMemberships";

// The app's checks before it writes as a group for a member, through the
// group's one session (which an admin connected).

const ORG = "did:web:org.example";
const ADMIN = "did:plc:admin";
const MEMBER = "did:plc:member";
const MANAGER = "did:plc:manager";

// pear's built-in admin and member, and a role that manages members:
// it may change memberships and assign only "member" and "helper".
const ROLES = [
  {
    rkey: "admin",
    value: {
      displayName: "Admin",
      canAssign: ["*"],
      permissions: [
        "space:*?collection=*&manage=create&manage=update&manage=delete",
        "include:org.atgrp.authManageAdmin",
      ],
    },
  },
  { rkey: "member", value: { displayName: "Member", default: true } },
  {
    rkey: "manager",
    value: {
      displayName: "Manager",
      canAssign: ["member", "helper"],
      permissions: [
        "space:org.atgrp.members?collection=org.atgrp.membership&action=update",
      ],
    },
  },
];

const MEMBERSHIPS = [
  { rkey: ADMIN, value: { roles: ["admin", "member"] } },
  { rkey: MEMBER, value: { roles: ["member"] } },
  { rkey: MANAGER, value: { roles: ["manager", "member"] } },
];

// The roster comes from D1, where the group's stream syncs it.
beforeEach(() => seedMemberships(ORG, MEMBERSHIPS));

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
    ) as Effect.Effect<A, E, never>,
  );
}

const refused = (exit: Exit.Exit<unknown, unknown>) =>
  Exit.isFailure(exit) && Cause.squash(exit.cause) instanceof Forbidden;

describe("requireCan", () => {
  it("refuses a plain member what only admins may", async () => {
    for (const can of ["editAbout", "editRoles", "invite"] as const) {
      expect(refused(await run(requireCan(MEMBER, ORG, can)))).toBe(true);
    }
  });

  it("allows what the member's roles grant", async () => {
    expect(
      Exit.isSuccess(await run(requireCan(MANAGER, ORG, "assignRoles"))),
    ).toBe(true);
    expect(refused(await run(requireCan(MANAGER, ORG, "editRoles")))).toBe(
      true,
    );
    expect(Exit.isSuccess(await run(requireCan(ADMIN, ORG, "editRoles")))).toBe(
      true,
    );
  });

  it("refuses someone who isn't in the group", async () => {
    expect(
      refused(await run(requireCan("did:plc:stranger", ORG, "invite"))),
    ).toBe(true);
  });
});

describe("requireAssignable", () => {
  const assign = (did: string, roles: string[]) =>
    run(
      groupAccess(did, ORG).pipe(
        Effect.flatMap((a) => requireAssignable(a, roles)),
      ),
    );

  it("allows the roles in the member's canAssign union", async () => {
    expect(Exit.isSuccess(await assign(MANAGER, ["member", "helper"]))).toBe(
      true,
    );
  });

  it("refuses a role outside it, such as admin for a manager", async () => {
    expect(refused(await assign(MANAGER, ["admin"]))).toBe(true);
    expect(refused(await assign(MEMBER, ["member"]))).toBe(true);
  });

  it("allows every role for a member whose union has *", async () => {
    expect(Exit.isSuccess(await assign(ADMIN, ["admin", "new-role"]))).toBe(
      true,
    );
  });
});

describe("requireCanAssignEntries", () => {
  const entries = (did: string, list: string[]) =>
    run(
      groupAccess(did, ORG).pipe(
        Effect.flatMap((a) => requireCanAssignEntries(a, list)),
      ),
    );

  it("lets a role be given only what the member may assign", async () => {
    expect(Exit.isSuccess(await entries(MANAGER, ["helper"]))).toBe(true);
    expect(refused(await entries(MANAGER, ["admin"]))).toBe(true);
  });

  it("lets only a member whose union has * hand out *", async () => {
    expect(refused(await entries(MANAGER, ["*"]))).toBe(true);
    expect(Exit.isSuccess(await entries(ADMIN, ["*"]))).toBe(true);
  });
});

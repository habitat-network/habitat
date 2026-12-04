import { env } from "cloudflare:workers";
import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { beforeEach } from "vitest";
import * as atgrp from "internal/atgrp";
import { getDb, isMemberOf, upsertConnectedOrg, upsertMembership } from "@/db";
import { connectedOrgs, memberships } from "@/db/schema";
import { AppEnv, CurrentSession, Database } from "@/server/effect/services";
import { GroupAccess } from "@/server/group/access";
import { enterOrg, requireOrg } from "@/server/group/gate";
import { GroupHosts } from "@/server/hosts/groupHosts";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { delEvent, indexEvents } from "./events";
import { FakePear, holdGroup, MEMBER_ROLE, nsidOf } from "./fakeGroup";
import { fakeTransport } from "./fakeTransport";

// The group gate: enterOrg checks membership with the group's host as the
// member enters a group; requireOrg admits from the memberships index,
// falling back to that check when there is no row.

const ORG = "did:web:org.example" as DidString;
const MEMBER = "did:plc:member" as DidString;
const db = getDb(env);

beforeEach(async () => {
  await db.delete(memberships);
  await db.delete(connectedOrgs);
  await upsertConnectedOrg(db, {
    orgDid: ORG,
    name: "Org",
    connectedBy: "did:plc:admin",
  });
});

interface Setup {
  pear: FakePear;
  // touch rejects when the group's Durable Object is unreachable.
  touchFails?: boolean;
  // The group's session no longer refreshes.
  lapsed?: boolean;
}

const touches: string[] = [];

const layer = ({ pear, touchFails, lapsed }: Setup) => {
  const groupHost = {
    touch: () => {
      touches.push(ORG);
      return touchFails
        ? Promise.reject(new Error("object unreachable"))
        : Promise.resolve();
    },
  };
  const appEnv = Layer.succeed(AppEnv, {
    ...env,
    GROUP_HOST: {
      idFromName: (name: string) => name,
      get: () => groupHost,
    },
  } as unknown as Env);
  const transport = fakeTransport((req) =>
    lapsed && req.as === "group"
      ? Response.json(
          { error: "SessionUnavailable", message: "gone" },
          { status: 401 },
        )
      : pear.handle(req),
  );
  const xrpc = Xrpc.layer.pipe(Layer.provide(transport));
  const credentials = Layer.succeed(
    SpaceCredentials,
    SpaceCredentials.of({
      as: () => {
        throw new Error("no credential reads in the gate's tests");
      },
    }),
  );
  return Layer.mergeAll(
    GroupHosts.layer,
    GroupAccess.layer.pipe(Layer.provide(credentials)),
    xrpc,
    Layer.succeed(Database, db),
    Layer.succeed(CurrentSession, {
      data: { did: MEMBER },
      update: () => Effect.void,
      clear: Effect.void,
    } as unknown as CurrentSession["Service"]),
  ).pipe(Layer.provideMerge(xrpc), Layer.provide(appEnv));
};

// aMember is a pear whose group lists MEMBER.
const aMember = () =>
  holdGroup(new FakePear(), ORG, {
    roles: [MEMBER_ROLE],
    memberships: [{ rkey: MEMBER, value: { roles: ["member"] } }],
  });
const notAMember = () =>
  holdGroup(new FakePear(), ORG, { roles: [MEMBER_ROLE], memberships: [] });

const hasRow = () => Effect.promise(() => isMemberOf(db, ORG, MEMBER));
const addRow = () =>
  Effect.promise(() =>
    upsertMembership(db, { orgDid: ORG, memberDid: MEMBER, roles: ["member"] }),
  );

describe("enterOrg", () => {
  it.effect(
    "admits a member with one getRecord as the group and upserts their memberships row",
    () =>
      Effect.gen(function* () {
        const pear = aMember();
        const ctx = yield* enterOrg(ORG).pipe(Effect.provide(layer({ pear })));
        assert.deepStrictEqual(ctx, { did: MEMBER, org: ORG });
        assert.deepStrictEqual(pear.nsids(), ["com.atproto.space.getRecord"]);
        assert.strictEqual(pear.requests[0].as, "group");
        assert.isTrue(yield* hasRow());
      }),
  );

  it.effect(
    "refuses a removed member and deletes their stale memberships row",
    () =>
      Effect.gen(function* () {
        yield* addRow();
        const error = yield* enterOrg(ORG).pipe(
          Effect.provide(layer({ pear: notAMember() })),
          Effect.flip,
        );
        assert.strictEqual(error._tag, "NotAMember");
        assert.isFalse(yield* hasRow());
      }),
  );

  it.effect("succeeds when GroupHosts.touch fails", () =>
    Effect.gen(function* () {
      const ctx = yield* enterOrg(ORG).pipe(
        Effect.provide(layer({ pear: aMember(), touchFails: true })),
      );
      assert.strictEqual(ctx.org, ORG);
    }),
  );

  it.effect(
    "a SpaceNotFound or 5xx answer fails the call and keeps the memberships row",
    () =>
      Effect.gen(function* () {
        yield* addRow();
        for (const [error, status] of [
          ["SpaceNotFound", 400],
          ["InternalServerError", 502],
        ] as const) {
          const pear = aMember();
          pear.other = () => Response.json({ error }, { status });
          const failed = yield* enterOrg(ORG).pipe(
            Effect.provide(layer({ pear })),
            Effect.flip,
          );
          assert.strictEqual(failed._tag, "HabitatError");
          assert.isTrue(yield* hasRow());
        }
      }),
  );

  it.effect("an unconnected group fails OrgNotConnected", () =>
    Effect.gen(function* () {
      yield* Effect.promise(() => db.delete(connectedOrgs));
      const pear = aMember();
      const error = yield* enterOrg(ORG).pipe(
        Effect.provide(layer({ pear })),
        Effect.flip,
      );
      assert.strictEqual(error._tag, "OrgNotConnected");
      assert.strictEqual(pear.requests.length, 0);
    }),
  );

  it.effect(
    "the group's lapsed session fails OrgNotConnected, not SessionExpired for the member",
    () =>
      Effect.gen(function* () {
        const error = yield* enterOrg(ORG).pipe(
          Effect.provide(layer({ pear: aMember(), lapsed: true })),
          Effect.flip,
        );
        assert.strictEqual(error._tag, "OrgNotConnected");
      }),
  );
});

describe("requireOrg", () => {
  it.effect(
    "admits a member from the memberships row with no call to pear",
    () =>
      Effect.gen(function* () {
        yield* addRow();
        const pear = aMember();
        const ctx = yield* requireOrg(ORG).pipe(
          Effect.provide(layer({ pear })),
        );
        assert.deepStrictEqual(ctx, { did: MEMBER, org: ORG });
        assert.strictEqual(pear.requests.length, 0);
      }),
  );

  it.effect(
    "falls back to the enterOrg check when there is no row, and admits a new member",
    () =>
      Effect.gen(function* () {
        const pear = aMember();
        yield* requireOrg(ORG).pipe(Effect.provide(layer({ pear })));
        assert.deepStrictEqual(pear.requests.map(nsidOf), [
          "com.atproto.space.getRecord",
        ]);
        assert.isTrue(yield* hasRow());
      }),
  );

  it.effect("refuses a non-member with no row after the fallback check", () =>
    Effect.gen(function* () {
      const error = yield* requireOrg(ORG).pipe(
        Effect.provide(layer({ pear: notAMember() })),
        Effect.flip,
      );
      assert.strictEqual(error._tag, "NotAMember");
    }),
  );

  it.effect("succeeds when GroupHosts.touch fails", () =>
    Effect.gen(function* () {
      yield* addRow();
      const ctx = yield* requireOrg(ORG).pipe(
        Effect.provide(layer({ pear: aMember(), touchFails: true })),
      );
      assert.strictEqual(ctx.org, ORG);
    }),
  );

  it.effect(
    "refuses a member whose row the stream's membership delete removed",
    () =>
      Effect.gen(function* () {
        yield* addRow();
        // The stream indexes the group deleting their membership record.
        yield* Effect.promise(() =>
          indexEvents(
            delEvent(
              atgrp.membersSpace(ORG),
              ORG,
              atgrp.MEMBERSHIP_COLLECTION,
              MEMBER,
            ),
          ),
        );
        assert.isFalse(yield* hasRow());
        const error = yield* requireOrg(ORG).pipe(
          Effect.provide(layer({ pear: notAMember() })),
          Effect.flip,
        );
        assert.strictEqual(error._tag, "NotAMember");
      }),
  );

  it.effect("refuses something that isn't a DID without asking anyone", () =>
    Effect.gen(function* () {
      const pear = aMember();
      const error = yield* requireOrg("not-a-did").pipe(
        Effect.provide(layer({ pear })),
        Effect.flip,
      );
      assert.strictEqual(error._tag, "NotAMember");
      assert.strictEqual(pear.requests.length, 0);
    }),
  );
});

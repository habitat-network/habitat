import { env } from "cloudflare:workers";
import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { beforeEach } from "vitest";
import * as atgrp from "internal/atgrp";
import { getDb, upsertConnectedOrg } from "@/db";
import { connectedOrgs } from "@/db/schema";
import { Database } from "@/server/effect/services";
import { GroupAccess, groupAccess } from "@/server/group/access";
import { groupRecords } from "@/server/group/reader";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { org as lex } from "api";
import {
  ADMIN_ROLE,
  FakePear,
  holdGroup,
  MEMBER_ROLE,
  nsidOf,
} from "./fakeGroup";
import { fakeTransport } from "./fakeTransport";

// GroupAccess over the group's own records, read through groupRecords: as
// the group when it's connected, with the reader's credential when not.

const ORG = "did:web:org.example" as DidString;
const ADMIN = "did:plc:admin" as DidString;
const MEMBER = "did:plc:member" as DidString;
const db = getDb(env);

beforeEach(async () => {
  await db.delete(connectedOrgs);
});

const connect = Effect.promise(() =>
  upsertConnectedOrg(db, { orgDid: ORG, name: "Org", connectedBy: ADMIN }),
);

const group = () =>
  holdGroup(new FakePear(), ORG, {
    roles: [ADMIN_ROLE, MEMBER_ROLE],
    memberships: [
      { rkey: ADMIN, value: { roles: ["admin", "member"] } },
      { rkey: MEMBER, value: { roles: ["member"] } },
    ],
  });

// credentialReads records each credential read: who read whose repo.
const credentialReads: string[] = [];

const layer = (pear: FakePear) => {
  const xrpc = Xrpc.layer.pipe(Layer.provide(fakeTransport(pear.handle)));
  const credentials = Layer.succeed(
    SpaceCredentials,
    SpaceCredentials.of({
      asGroup: () => {
        throw new Error("unused");
      },
      asUser: (reader) => ({
        records: (repo) => ({
          get: () =>
            Effect.sync(() => {
              credentialReads.push(`${reader} get ${repo}`);
              return undefined;
            }),
          list: () =>
            Effect.sync(() => {
              credentialReads.push(`${reader} list ${repo}`);
              return [];
            }),
        }),
        listWriters: () => Effect.die("unused"),
        getBlob: () => Effect.die("unused"),
      }),
    }),
  );
  return GroupAccess.layer.pipe(
    Layer.provideMerge(Layer.mergeAll(xrpc, credentials)),
    Layer.provideMerge(Layer.succeed(Database, db)),
  );
};

describe("GroupAccess", () => {
  it.effect(
    "two access calls in one request make one membership read and one roles read",
    () =>
      Effect.gen(function* () {
        yield* connect;
        const pear = group();
        const [first, second] = yield* Effect.gen(function* () {
          const a = yield* groupAccess(MEMBER, ORG);
          const b = yield* groupAccess(MEMBER, ORG);
          return [a, b] as const;
        }).pipe(Effect.provide(layer(pear)));
        assert.deepStrictEqual(first.roles, ["member"]);
        assert.deepStrictEqual(second.roles, ["member"]);
        assert.deepStrictEqual(pear.requests.map(nsidOf).sort(), [
          "com.atproto.space.getRecord",
          "com.atproto.space.listRecords",
        ]);
      }),
  );

  it.effect("reads afresh in the next request", () =>
    Effect.gen(function* () {
      yield* connect;
      const pear = group();
      yield* groupAccess(MEMBER, ORG).pipe(Effect.provide(layer(pear)));
      yield* groupAccess(MEMBER, ORG).pipe(Effect.provide(layer(pear)));
      assert.strictEqual(pear.requests.length, 4);
    }),
  );

  it.effect("reads the roster from the group's membership records", () =>
    Effect.gen(function* () {
      yield* connect;
      const roster = yield* GroupAccess.use((a) => a.roster(ORG, MEMBER)).pipe(
        Effect.provide(layer(group())),
      );
      assert.deepStrictEqual(
        roster.map((m) => [m.did, m.roles]),
        [
          [ADMIN, ["admin", "member"]],
          [MEMBER, ["member"]],
        ],
      );
    }),
  );
});

describe("groupRecords", () => {
  const readAbout = Effect.gen(function* () {
    return yield* groupRecords(ORG, MEMBER).get(lex.atgrp.about.main, {
      space: atgrp.metaSpace(ORG),
      rkey: "self",
    });
  });

  it.effect("reads as the group when it's connected", () =>
    Effect.gen(function* () {
      yield* connect;
      credentialReads.length = 0;
      const pear = group();
      yield* readAbout.pipe(Effect.provide(layer(pear)));
      assert.strictEqual(pear.requests[0].as, "group");
      assert.strictEqual(pear.requests[0].did, ORG);
      assert.deepStrictEqual(credentialReads, []);
    }),
  );

  it.effect("reads with the reader's credential when it isn't", () =>
    Effect.gen(function* () {
      credentialReads.length = 0;
      const pear = group();
      yield* readAbout.pipe(Effect.provide(layer(pear)));
      assert.strictEqual(pear.requests.length, 0);
      assert.deepStrictEqual(credentialReads, [`${MEMBER} get ${ORG}`]);
    }),
  );

  it.effect(
    "falls back to the credential when the group's session lapsed",
    () =>
      Effect.gen(function* () {
        yield* connect;
        credentialReads.length = 0;
        const pear = group();
        pear.other = () =>
          Response.json(
            { error: "SessionUnavailable", message: "gone" },
            { status: 401 },
          );
        yield* readAbout.pipe(Effect.provide(layer(pear)));
        assert.deepStrictEqual(credentialReads, [`${MEMBER} get ${ORG}`]);
      }),
  );
});

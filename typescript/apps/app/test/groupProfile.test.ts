import { env } from "cloudflare:workers";
import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { beforeEach } from "vitest";
import * as atgrp from "internal/atgrp";
import { getDb, upsertConnectedOrg } from "@/db";
import { connectedOrgs } from "@/db/schema";
import { AppEnv, Database } from "@/server/effect/services";
import {
  getProfiles,
  groupNames,
  readGroupProfile,
} from "@/server/group/profile";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { SessionExpired } from "@/server/xrpc/errors";
import { FakePear, nsidOf } from "./fakeGroup";
import { fakeTransport } from "./fakeTransport";

// A group's profile and names, read as the connected group, and people's
// profiles from the group host's getProfiles, proxied by the member's PDS.

const ORG = "did:web:org.example" as DidString;
const MEMBER = "did:plc:alice" as DidString;
const BOB = "did:plc:bob" as DidString;
const db = getDb(env);
const EMPTY = { name: null, description: null, avatarUrl: null };

beforeEach(async () => {
  await db.delete(connectedOrgs);
  await upsertConnectedOrg(db, {
    orgDid: ORG,
    name: "Old name",
    connectedBy: MEMBER,
  });
});

const layer = (pear: FakePear) => {
  const xrpc = Xrpc.layer.pipe(Layer.provide(fakeTransport(pear.handle)));
  return Layer.mergeAll(
    xrpc,
    Layer.succeed(Database, db),
    Layer.succeed(AppEnv, env as Env),
    Layer.succeed(
      SpaceCredentials,
      SpaceCredentials.of({
        asUser: () => {
          throw new Error("the group is connected");
        },
        asGroup: () => {
          throw new Error("the group is connected");
        },
      }),
    ),
  );
};

const withAbout = (value?: Record<string, unknown>) => {
  const pear = new FakePear();
  if (value) {
    pear.hold({
      space: atgrp.metaSpace(ORG),
      repo: ORG,
      collection: atgrp.ABOUT_COLLECTION,
      rkey: "self",
      value,
    });
  }
  return pear;
};

describe("readGroupProfile", () => {
  it.effect("reads the group's name", () =>
    Effect.gen(function* () {
      const profile = yield* readGroupProfile(MEMBER, ORG).pipe(
        Effect.provide(layer(withAbout({ displayName: "Org" }))),
      );
      assert.strictEqual(profile.name, "Org");
    }),
  );

  it.effect("reports an expired session, so the member is signed out", () =>
    Effect.gen(function* () {
      yield* Effect.promise(() => db.delete(connectedOrgs));
      const expired = yield* readGroupProfile(MEMBER, ORG).pipe(
        Effect.provide(
          Layer.mergeAll(
            layer(new FakePear()),
            Layer.succeed(
              SpaceCredentials,
              SpaceCredentials.of({
                asGroup: () => {
                  throw new Error("unused");
                },
                asUser: (reader) => ({
                  records: () => ({
                    get: () =>
                      Effect.fail(
                        new SessionExpired({
                          did: reader,
                          message: "gone",
                        }),
                      ),
                    list: () => Effect.die("unused"),
                  }),
                  listWriters: () => Effect.die("unused"),
                  getBlob: () => Effect.die("unused"),
                }),
              }),
            ),
          ),
        ),
        Effect.flip,
      );
      assert.strictEqual(expired._tag, "SessionExpired");
    }),
  );

  it.effect("shows no name when the group's host fails", () =>
    Effect.gen(function* () {
      const pear = withAbout();
      pear.other = () =>
        Response.json({ error: "InternalServerError" }, { status: 500 });
      const profile = yield* readGroupProfile(MEMBER, ORG).pipe(
        Effect.provide(layer(pear)),
      );
      assert.deepStrictEqual(profile, EMPTY);
    }),
  );

  it.effect("shows no name when the group has no profile", () =>
    Effect.gen(function* () {
      const profile = yield* readGroupProfile(MEMBER, ORG).pipe(
        Effect.provide(layer(withAbout())),
      );
      assert.deepStrictEqual(profile, EMPTY);
    }),
  );

  it.effect("links the avatar the about record names", () =>
    Effect.gen(function* () {
      const cid = "bafkreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";
      const profile = yield* readGroupProfile(MEMBER, ORG).pipe(
        Effect.provide(
          layer(
            withAbout({
              displayName: "Org",
              avatar: {
                $type: "blob",
                ref: { $link: cid },
                mimeType: "image/png",
                size: 12,
              },
            }),
          ),
        ),
      );
      assert.include(profile.avatarUrl ?? "", cid);
    }),
  );
});

describe("groupNames", () => {
  it.effect("reads a group's name from its about record", () =>
    Effect.gen(function* () {
      const names = yield* groupNames(MEMBER, [ORG]).pipe(
        Effect.provide(layer(withAbout({ displayName: "Atgrp name" }))),
      );
      assert.deepStrictEqual(names.get(ORG), {
        name: "Atgrp name",
        avatarUrl: null,
        connected: true,
      });
    }),
  );

  it.effect("falls back to the cached name when the profile has none", () =>
    Effect.gen(function* () {
      const names = yield* groupNames(MEMBER, [ORG]).pipe(
        Effect.provide(layer(withAbout())),
      );
      assert.deepStrictEqual(names.get(ORG), {
        name: "Old name",
        avatarUrl: null,
        connected: true,
      });
    }),
  );
});

describe("getProfiles", () => {
  const profilesPear = (answer: () => Response) => {
    const pear = new FakePear();
    pear.other = (_req, nsid) =>
      nsid === "network.habitat.actor.getProfiles" ? answer() : undefined;
    return pear;
  };

  it.effect(
    "asks the group host as the member, proxied, with the group named",
    () =>
      Effect.gen(function* () {
        const pear = profilesPear(() =>
          Response.json({
            profiles: [
              {
                did: MEMBER,
                handle: "alice.example",
                displayName: "Alice",
                avatarUrl: "https://cdn.example/alice.jpg",
              },
              { did: BOB, handle: BOB },
            ],
          }),
        );
        const profiles = yield* getProfiles(
          MEMBER,
          [MEMBER, BOB, MEMBER],
          ORG,
        ).pipe(Effect.provide(layer(pear)));
        assert.deepStrictEqual(profiles.get(MEMBER), {
          did: MEMBER,
          handle: "alice.example",
          displayName: "Alice",
          bio: undefined,
          avatarUrl: "https://cdn.example/alice.jpg",
        });
        // pear answers a DID without a handle with the DID itself.
        assert.isUndefined(profiles.get(BOB)?.handle);
        const req = pear.requests[0];
        assert.strictEqual(nsidOf(req), "network.habitat.actor.getProfiles");
        assert.deepStrictEqual([req.as, req.did], ["user", MEMBER]);
        const url = new URL(req.path, "https://pear.test");
        assert.deepStrictEqual(url.searchParams.getAll("dids"), [MEMBER, BOB]);
        assert.strictEqual(url.searchParams.get("org"), ORG);
        const proxy = new Headers(req.init.headers).get("atproto-proxy");
        assert.match(proxy ?? "", /^did:web:.*#atgrp$/);
      }),
  );

  it.effect("shows no one's profile when Habitat fails", () =>
    Effect.gen(function* () {
      const profiles = yield* getProfiles(MEMBER, [BOB], ORG).pipe(
        Effect.provide(
          layer(
            profilesPear(() =>
              Response.json({ error: "BadGateway" }, { status: 502 }),
            ),
          ),
        ),
      );
      assert.strictEqual(profiles.size, 0);
    }),
  );
});

import { env } from "cloudflare:workers";
import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { beforeEach } from "vitest";
import {
  getDb,
  selfSpaceUri,
  upsertConnectedOrg,
  upsertMembership,
  upsertMemory,
  upsertMemoryAccess,
} from "@/db";
import {
  connectedOrgs,
  memberships,
  memories,
  memoryAccess,
} from "@/db/schema";
import { AppEnv, CurrentSession, Database } from "@/server/effect/services";
import { GroupAccess } from "@/server/group/access";
import { requireOrg } from "@/server/group/gate";
import { GroupHosts } from "@/server/hosts/groupHosts";
import { memoryViews } from "@/server/memories/views";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { FakePear, holdGroup, MEMBER_ROLE } from "./fakeGroup";
import { fakeXrpc } from "./fakeXrpc";

// listMemories is orgFn(requireOrg, memoryViews): the membership gate runs
// first, then the body lists what the signed-in member can read. These run
// that composition as a given viewer.

const ORG = "did:web:org.example" as DidString;
const ALICE = "did:plc:alice" as DidString;
const BOB = "did:plc:bob" as DidString;
const CAROL = "did:plc:carol" as DidString;
const OUTSIDER = "did:plc:outsider" as DidString;
const TYPE = "network.habitat.memory.space";
const NOTE = "network.habitat.memory.note";
const db = getDb(env);

const space = (key: string) => `at:space/${ORG}/${TYPE}/${key}`;

async function addMemory(
  spaceUri: string,
  rkey: string,
  authorDid: string,
  extra: { title?: string; client?: string; createdAt: number },
) {
  await upsertMemory(db, {
    uri: `${spaceUri}/${authorDid}/${NOTE}/${rkey}`,
    spaceUri,
    orgDid: ORG,
    authorDid,
    title: extra.title ?? null,
    content: `content of ${rkey}`,
    client: extra.client ?? null,
    createdAt: extra.createdAt,
  });
}

const grant = (spaceUri: string, subject: string, relation: string) =>
  upsertMemoryAccess(db, {
    uri: `${spaceUri}/${ORG}/rel/${subject}`,
    spaceUri,
    subjectDid: subject,
    relation,
  });

beforeEach(async () => {
  await db.delete(memories);
  await db.delete(memoryAccess);
  await db.delete(memberships);
  await db.delete(connectedOrgs);
  await upsertConnectedOrg(db, {
    orgDid: ORG,
    name: "Org",
    connectedBy: ALICE,
  });
  for (const did of [ALICE, BOB, CAROL]) {
    await upsertMembership(db, {
      orgDid: ORG,
      memberDid: did,
      roles: ["member"],
    });
  }
  // Alice's memory shared with Bob, Carol's private one, and a self one.
  await addMemory(selfSpaceUri(ORG), "self1", ALICE, {
    title: "Everyone",
    createdAt: 3,
  });
  await addMemory(space("shared"), "shared1", ALICE, {
    client: "Claude",
    createdAt: 2,
  });
  await grant(space("shared"), ALICE, "manager");
  await grant(space("shared"), BOB, "reader");
  await addMemory(space("carols"), "carols1", CAROL, { createdAt: 1 });
  await grant(space("carols"), CAROL, "manager");
});

// asViewer runs the gated body as viewer, with a pear whose group lists
// only the people in members (the gate's fallback when a row is missing).
const asViewer = (viewer: DidString, members: DidString[] = []) => {
  const pear = new FakePear();
  holdGroup(pear, ORG, {
    roles: [MEMBER_ROLE],
    memberships: members.map((m) => ({
      rkey: m,
      value: { roles: ["member"] },
    })),
  });
  pear.other = (_req, nsid) =>
    nsid === "network.habitat.actor.getProfiles"
      ? Response.json({
          profiles: [
            { did: ALICE, handle: "alice.test", displayName: "Alice" },
          ],
        })
      : undefined;
  const xrpc = fakeXrpc(pear.handle);
  const credentials = Layer.succeed(
    SpaceCredentials,
    SpaceCredentials.of({
      asUser: () => {
        throw new Error("no credential reads here");
      },
      asGroup: () => {
        throw new Error("no credential reads here");
      },
    }),
  );
  const appEnv = Layer.succeed(AppEnv, {
    ...env,
    GROUP_HOST: {
      idFromName: (name: string) => name,
      get: () => ({ touch: () => Promise.resolve() }),
    },
  } as unknown as Env);
  const services = Layer.mergeAll(
    GroupHosts.layer,
    GroupAccess.layer.pipe(Layer.provideMerge(credentials)),
    xrpc,
    Layer.succeed(Database, db),
    Layer.succeed(CurrentSession, {
      data: { did: viewer },
      update: () => Effect.void,
      clear: Effect.void,
    } as unknown as CurrentSession["Service"]),
  ).pipe(Layer.provideMerge(xrpc), Layer.provide(appEnv));
  return requireOrg(ORG).pipe(
    Effect.flatMap((ctx) => Effect.gen(() => memoryViews(ctx))),
    Effect.provide(services),
  );
};

describe("listMemories", () => {
  it.effect(
    "lists what the viewer can read, not another member's private memory",
    () =>
      Effect.gen(function* () {
        const views = yield* asViewer(BOB);
        assert.deepStrictEqual(
          views.map((v) => v.content),
          ["content of self1", "content of shared1"],
        );
      }),
  );

  it.effect("shows the audience of each memory", () =>
    Effect.gen(function* () {
      assert.deepStrictEqual(
        (yield* asViewer(BOB)).map((v) => v.audience),
        [{ kind: "everyone" }, { kind: "members", count: 2 }],
      );
      assert.deepStrictEqual(
        (yield* asViewer(CAROL)).map((v) => v.audience),
        [{ kind: "everyone" }, { kind: "private" }],
      );
    }),
  );

  it.effect("carries the author's profile, the client and the title", () =>
    Effect.gen(function* () {
      const [self, shared] = yield* asViewer(BOB);
      assert.deepStrictEqual(self?.author, {
        did: ALICE,
        handle: "alice.test",
        displayName: "Alice",
      });
      assert.strictEqual(self?.title, "Everyone");
      assert.strictEqual(shared?.client, "Claude");
      assert.strictEqual(shared?.title, null);
    }),
  );

  it.effect("rejects a non-member before reading any memory", () =>
    Effect.gen(function* () {
      const error = yield* asViewer(OUTSIDER).pipe(Effect.flip);
      assert.strictEqual(error._tag, "NotAMember");
    }),
  );
});

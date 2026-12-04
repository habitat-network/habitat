import { env } from "cloudflare:workers";
import { runInDurableObject } from "cloudflare:test";
import type { DidString, NsidString, SpaceRefString } from "@atproto/syntax";
import {
  ConnectionError,
  LexIndexer,
  type Transport,
} from "@habitat-network/jetstream/effect";
import { assert, describe, it } from "@effect/vitest";
import {
  type Cause,
  Clock,
  Effect,
  Exit,
  Fiber,
  Layer,
  Queue,
  Ref,
  Stream,
} from "effect";
import { TestClock } from "effect/testing";
import { afterEach, beforeEach, vi } from "vitest";
import { fileByUri, getDb, upsertConnectedOrg } from "@/db";
import { connectedOrgs, files } from "@/db/schema";
import { IsolateLayer, RequestLayer } from "@/server/effect/layers";
import { deleteFileRecord, putFileRecord } from "@/server/files/files.server";
import type { GroupHost } from "@/server/hosts/groupHost";
import { GroupHosts } from "@/server/hosts/groupHosts";
import { groupStream, IDLE } from "@/server/hosts/groupStream";
import { appIndexer } from "@/server/index/indexer";
import { deleteRecordIndexed, putRecordIndexed } from "@/server/index/writes";
import { Xrpc } from "@/server/xrpc/client";
import { TEST_DID_HEADER } from "./fakeOAuth";
import { fakeTransport, type FakeRequest } from "./fakeTransport";

vi.mock("../src/server/oauth", () => import("./fakeOAuth"));

// The group's stream. Its lifecycle (catch-up, live, idle, FutureCursor,
// ExpiredToken) runs the groupStream Effect directly, on the test's clock,
// against a fake subscribe endpoint. Then GroupHost's wiring (touch,
// awaitRecord) end to end inside workerd: the real Durable Object, its
// session, and a fake pear behind the global fetch. A Durable Object runs on
// its own clock, so those tests never wait on time.

const ORG = "did:web:org.example" as DidString;
const NOTE = "network.habitat.note";
const NOTE_SPACE = `at:space/${ORG}/network.habitat.docs/d1`;
const noteUri = (rkey: string) => `${NOTE_SPACE}/${ORG}/${NOTE}/${rkey}`;

function notePayload(seq: number, rkey: string) {
  return {
    $type: "network.habitat.space.subscribe#commit",
    seq,
    space: NOTE_SPACE,
    did: ORG,
    uri: noteUri(rkey),
    time: "2026-11-20T00:00:00.000000Z",
    rev: "3l3qo2vutsw2b",
    operation: "create",
    collection: NOTE,
    rkey,
    cid: `bafyrei${rkey}`,
    record: { $type: NOTE, text: rkey },
  };
}
const message = (payload: unknown) =>
  JSON.stringify({ $type: "message", payload });

// FakePear is the subscribe endpoint and getSnapshot for groupStream: each
// connection gets the frames pushed to it from the cursor it asked for.
class FakePear {
  log: { seq: number; frame: string }[] = [];
  connects: URL[] = [];
  snapshots: URL[] = [];
  // What getSnapshot answers, by afterSeq.
  snapshot: (after: number) => { events: unknown[]; tip: number } = (
    after,
  ) => ({ events: [], tip: after });
  private live: Queue.Queue<string, ConnectionError | Cause.Done> | undefined;

  push(seq: number, frame: string) {
    this.log.push({ seq, frame });
    if (this.live) Queue.offerUnsafe(this.live, frame);
  }
  pushRaw(frame: string) {
    if (this.live) Queue.offerUnsafe(this.live, frame);
  }

  transport: Transport = (url) =>
    Stream.callback<string, ConnectionError>((queue) =>
      Effect.sync(() => {
        this.connects.push(url);
        this.live = queue;
        const cursor = Number(url.searchParams.get("cursor") ?? Infinity);
        for (const { seq, frame } of this.log) {
          if (seq >= cursor) Queue.offerUnsafe(queue, frame);
        }
      }),
    );

  fetch = async (input: string) => {
    const url = new URL(input, "https://pear.test");
    this.snapshots.push(url);
    const after = Number(url.searchParams.get("afterSeq"));
    const { events, tip } = this.snapshot(after);
    return Response.json({ events, plannedThroughSeq: tip, tipSeq: tip });
  };
}

// streamSetup runs groupStream against a FakePear, indexing notes into a
// map, with the cursor kept in `saved`.
const streamSetup = Effect.fnUntraced(function* (saved?: number) {
  const pear = new FakePear();
  const indexed = new Map<string, unknown>();
  const cursor = { saved };
  const indexer = new LexIndexer({ mode: "spaces" }).commit(NOTE, {
    put: (e) => Effect.sync(() => void indexed.set(e.uri, e.record)),
  });
  // Touched as it starts.
  const lastUsed = yield* Ref.make(yield* Clock.currentTimeMillis);
  const fiber = yield* Effect.forkChild(
    groupStream({
      service: "https://pear.test",
      fetch: pear.fetch,
      indexer,
      cursor: {
        get: async () => cursor.saved,
        set: async (seq) => {
          cursor.saved = seq;
        },
      },
      lastUsed,
      transport: pear.transport,
      reconnect: { base: "1 millis" },
    }),
  );
  return { pear, indexed, cursor, lastUsed, fiber };
});

// until lets the stream's promises settle and its batches flush (on the
// test clock) until cond holds.
const until = Effect.fnUntraced(function* (cond: () => boolean) {
  for (let i = 0; i < 100 && !cond(); i++) {
    yield* Effect.promise(() => new Promise((r) => setTimeout(r, 5)));
    yield* TestClock.adjust("25 millis");
  }
  assert.isTrue(cond());
});

describe("groupStream", () => {
  it.effect(
    "catches up from the saved cursor via getSnapshot, then follows live",
    () =>
      Effect.gen(function* () {
        const { pear, indexed, cursor, fiber } = yield* streamSetup(2);
        pear.snapshot = () => ({ events: [notePayload(2, "a")], tip: 2 });
        yield* until(() => pear.connects.length === 1);
        // afterSeq is exclusive: resuming at 2 asks for what's after 1.
        assert.strictEqual(pear.snapshots[0].searchParams.get("afterSeq"), "1");
        assert.isTrue(indexed.has(noteUri("a")));
        assert.strictEqual(pear.connects[0].searchParams.get("cursor"), "3");

        pear.push(3, message(notePayload(3, "b")));
        yield* until(() => indexed.has(noteUri("b")));
        yield* until(() => cursor.saved === 4);
        yield* Fiber.interrupt(fiber);
      }),
  );

  it.effect("stops after IDLE without a touch and restarts on the next", () =>
    Effect.gen(function* () {
      const { pear, fiber, lastUsed } = yield* streamSetup();
      yield* until(() => pear.connects.length === 1);
      // A touch halfway keeps it open past the first IDLE.
      yield* TestClock.adjust("4 minutes");
      yield* Ref.set(lastUsed, 4 * 60_000 + 100);
      yield* TestClock.adjust("2 minutes");
      assert.isUndefined(fiber.pollUnsafe());
      yield* TestClock.adjust(IDLE);
      const exit = yield* Fiber.await(fiber);
      assert.isTrue(Exit.isSuccess(exit));

      // The next touch runs it again, from where it left off.
      const again = yield* streamSetup();
      yield* until(() => again.pear.connects.length === 1);
      yield* Fiber.interrupt(again.fiber);
    }),
  );

  it.effect(
    "a FutureCursor info frame clears the cursor and replays the snapshot from 0",
    () =>
      Effect.gen(function* () {
        const { pear, indexed, cursor, fiber } = yield* streamSetup(10);
        // pear's log was reset: its snapshot ends before the cursor, and the
        // socket says so.
        pear.snapshot = (after) =>
          after === 0
            ? { events: [notePayload(1, "a")], tip: 1 }
            : { events: [], tip: after };
        yield* until(() => pear.connects.length === 1);
        pear.pushRaw(
          message({
            $type: "network.habitat.space.subscribe#info",
            name: "FutureCursor",
            message: "cursor 10 is beyond the next seq 2",
          }),
        );
        yield* until(() => pear.connects.length === 2);
        assert.deepStrictEqual(
          pear.snapshots.map((u) => u.searchParams.get("afterSeq")),
          ["9", "0"],
        );
        assert.isTrue(indexed.has(noteUri("a")));
        assert.strictEqual(pear.connects[1].searchParams.get("cursor"), "2");
        assert.strictEqual(cursor.saved, 2);
        yield* Fiber.interrupt(fiber);
      }),
  );

  it.effect(
    "an ExpiredToken close reconnects with a refreshed token and the last seq",
    () =>
      Effect.gen(function* () {
        const { pear, indexed, fiber } = yield* streamSetup();
        yield* until(() => pear.connects.length === 1);
        pear.push(1, message(notePayload(1, "a")));
        yield* until(() => indexed.has(noteUri("a")));
        pear.pushRaw(JSON.stringify({ $type: "error", error: "ExpiredToken" }));
        yield* until(() => pear.connects.length === 2);
        assert.strictEqual(pear.connects[1].searchParams.get("cursor"), "2");
        // A reconnect, not a failure: the stream is still running.
        assert.isUndefined(fiber.pollUnsafe());
        yield* Fiber.interrupt(fiber);
      }),
  );
});

describe("appIndexer", () => {
  it("asks the stream for exactly the collections the app indexes", () => {
    assert.deepStrictEqual(appIndexer(env).collections()?.sort(), [
      "network.habitat.apps.app",
      "network.habitat.docs.comment",
      "network.habitat.docs.commentReply",
      "network.habitat.docs.crdt",
      "network.habitat.docs.info",
      "network.habitat.docs.markdown",
      "network.habitat.drop.file",
      "network.habitat.relationship.spaceRelation",
      "network.habitat.relationship.userRelation",
      "org.atgrp.membership",
    ]);
  });
});

// The indexed writes, with a fake transport and a fake stream.
describe("indexed writes", () => {
  const SPACE = `at:space/${ORG}/network.habitat.drop/3kfile` as SpaceRefString;
  const target = {
    space: SPACE,
    repo: ORG,
    collection: "network.habitat.drop.file" as NsidString,
    rkey: "self",
  };
  const WRITTEN = `${SPACE}/did:plc:alice/network.habitat.drop.file/self`;
  const WRITTEN_CID =
    "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";
  const setup = (
    handler: (req: FakeRequest) => Response,
    awaited: unknown[][],
  ) =>
    Layer.mergeAll(
      Xrpc.layer.pipe(Layer.provide(fakeTransport(handler))),
      Layer.succeed(
        GroupHosts,
        GroupHosts.of({
          touch: () => Effect.void,
          awaitRecord: (...args) => {
            awaited.push(args);
            return Effect.succeed(true);
          },
        }),
      ),
    );

  it.effect(
    "putRecordIndexed writes with the given client and reports indexed",
    () =>
      Effect.gen(function* () {
        const seen: FakeRequest[] = [];
        const awaited: unknown[][] = [];
        const result = yield* Effect.gen(function* () {
          const xrpc = yield* Xrpc;
          return yield* putRecordIndexed(ORG, xrpc.asUser("did:plc:alice"), {
            ...target,
            record: { $type: "network.habitat.drop.file", name: "a" },
          });
        }).pipe(
          Effect.provide(
            setup((req) => {
              seen.push(req);
              return Response.json({ uri: WRITTEN, cid: WRITTEN_CID });
            }, awaited),
          ),
        );
        assert.deepStrictEqual(result, {
          uri: WRITTEN,
          cid: WRITTEN_CID,
          indexed: true,
        });
        assert.strictEqual(seen[0].as, "user");
        assert.strictEqual(seen[0].did, "did:plc:alice");
        assert.isTrue(
          seen[0].path.startsWith("/xrpc/com.atproto.space.putRecord"),
        );
        assert.deepStrictEqual(awaited, [[ORG, WRITTEN, WRITTEN_CID]]);
      }),
  );

  it.effect(
    "deleteRecordIndexed of a missing record makes no wait and answers indexed: true",
    () =>
      Effect.gen(function* () {
        const awaited: unknown[][] = [];
        const result = yield* Effect.gen(function* () {
          const xrpc = yield* Xrpc;
          return yield* deleteRecordIndexed(ORG, xrpc.asGroup(ORG), target);
        }).pipe(
          Effect.provide(
            setup(
              (req) =>
                req.path.includes("getRecord")
                  ? Response.json({ error: "RecordNotFound" }, { status: 400 })
                  : Response.json({}),
              awaited,
            ),
          ),
        );
        assert.deepStrictEqual(result, { indexed: true });
        assert.deepStrictEqual(awaited, []);
      }),
  );
});

// GroupHost end to end: pear stands in behind the global fetch. The
// subscribe upgrade gets the server half of a WebSocketPair, and writes are
// answered (and their events sent down the stream) as pear would.
describe("GroupHost", () => {
  const SPACE = `at:space/${ORG}/network.habitat.drop/3kfile` as SpaceRefString;
  const URI = `${SPACE}/${ORG}/network.habitat.drop.file/self`;
  const BLOB = {
    $type: "blob",
    ref: {
      $link: "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku",
    },
    mimeType: "text/plain",
    size: 11,
  };
  const CID1 = "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";
  const CID2 = "bafyreihbb7oqfrxctnelmhaswbqmdbkj2zhx6bmbrbnyuo3s5vetbmwamu";
  const fileCommit = (seq: number, cid: string, name: string) => ({
    $type: "network.habitat.space.subscribe#commit",
    seq,
    space: SPACE,
    did: ORG,
    uri: URI,
    time: "2026-11-20T00:00:00.000000Z",
    rev: "3l3qo2vutsw2b",
    operation: seq === 1 ? "create" : "update",
    collection: "network.habitat.drop.file",
    rkey: "self",
    cid,
    record: {
      $type: "network.habitat.drop.file",
      name,
      file: BLOB,
      uploadedBy: "did:plc:alice",
      createdAt: "2026-10-08T12:00:00.000Z",
    },
  });
  const fileDelete = (seq: number) => ({
    $type: "network.habitat.space.subscribe#commit",
    seq,
    space: SPACE,
    did: ORG,
    uri: URI,
    time: "2026-11-20T00:00:00.000000Z",
    rev: "3l3qo2vutsw2c",
    operation: "delete",
    collection: "network.habitat.drop.file",
    rkey: "self",
  });

  let socket: WebSocket | undefined;
  let subscribes: URL[];
  let snapshots: URL[];
  let subscribeStatus: number;
  let snapshotGate: Promise<void>;
  let recordExists: boolean;
  const stub = (org: string = ORG) =>
    env.GROUP_HOST.get(env.GROUP_HOST.idFromName(org));

  // pear's socket half belongs to the I/O context of the GroupHost (the
  // object that made the subscribe call), so events are sent from inside
  // it, a moment after the write's response.
  const sendFromStream = (payload: unknown) =>
    setTimeout(
      () =>
        void runInDurableObject(stub(), () => socket?.send(message(payload))),
      20,
    );

  beforeEach(async () => {
    socket = undefined;
    subscribes = [];
    snapshots = [];
    subscribeStatus = 101;
    snapshotGate = Promise.resolve();
    recordExists = false;
    await getDb(env).delete(files);
    await getDb(env).delete(connectedOrgs);
    await upsertConnectedOrg(getDb(env), {
      orgDid: ORG,
      name: "Org",
      connectedBy: "did:plc:alice",
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const req = new Request(input, init);
        const url = new URL(req.url);
        const nsid = url.pathname.replace("/xrpc/", "");
        if (nsid === "network.habitat.space.getSnapshot") {
          assert.strictEqual(req.headers.get(TEST_DID_HEADER), ORG);
          snapshots.push(url);
          await snapshotGate;
          return Response.json({
            events: [fileCommit(1, CID1, "notes.txt")],
            plannedThroughSeq: 1,
            tipSeq: 1,
          });
        }
        if (nsid === "network.habitat.space.subscribe") {
          assert.strictEqual(req.headers.get(TEST_DID_HEADER), ORG);
          subscribes.push(url);
          if (subscribeStatus !== 101) {
            return Response.json(
              { error: "Forbidden" },
              { status: subscribeStatus },
            );
          }
          const pair = new WebSocketPair();
          pair[1].accept();
          socket = pair[1];
          return new Response(null, { status: 101, webSocket: pair[0] });
        }
        if (nsid === "com.atproto.space.getRecord") {
          return recordExists
            ? Response.json({ uri: URI, cid: CID2, value: {} })
            : Response.json({ error: "RecordNotFound" }, { status: 400 });
        }
        if (nsid === "com.atproto.space.putRecord") {
          sendFromStream(fileCommit(2, CID2, "renamed.txt"));
          return Response.json({ uri: URI, cid: CID2 });
        }
        if (nsid === "com.atproto.space.deleteRecord") {
          sendFromStream(fileDelete(3));
          return Response.json({});
        }
        return Response.json({ error: "NotFound" }, { status: 404 });
      }),
    );
  });

  afterEach(() => stub().stopStream());

  const TestLayer = RequestLayer.pipe(Layer.provideMerge(IsolateLayer));

  const waitFor = Effect.fnUntraced(function* (cond: () => Promise<boolean>) {
    for (let i = 0; i < 300; i++) {
      if (yield* Effect.promise(cond)) return;
      yield* Effect.promise(() => new Promise((r) => setTimeout(r, 10)));
    }
    assert.isTrue(yield* Effect.promise(cond));
  });

  it.live("touch starts the stream and returns before catch-up finishes", () =>
    Effect.gen(function* () {
      let release!: () => void;
      snapshotGate = new Promise((r) => (release = r));
      yield* Effect.promise(() => stub().touch());
      assert.isTrue(yield* Effect.promise(() => stub().isRunning()));
      assert.isUndefined(socket);
      release();
      yield* waitFor(async () => socket !== undefined);
    }),
  );

  it.live("a second touch shares the running stream", () =>
    Effect.gen(function* () {
      yield* Effect.promise(() =>
        Promise.all(Array.from({ length: 5 }, () => stub().touch())),
      );
      yield* waitFor(async () => socket !== undefined);
      yield* Effect.promise(() => stub().touch());
      assert.strictEqual(snapshots.length, 1);
      assert.strictEqual(subscribes.length, 1);
    }),
  );

  it.live("touch on an unconnected group does nothing", () =>
    Effect.gen(function* () {
      const other = stub("did:web:other.example");
      yield* Effect.promise(() => other.touch());
      assert.isFalse(yield* Effect.promise(() => other.isRunning()));
      assert.isFalse(yield* Effect.promise(() => other.awaitRecord(URI, CID2)));
      assert.strictEqual(snapshots.length, 0);
    }),
  );

  it.live("touch resolves when subscribe is refused", () =>
    Effect.gen(function* () {
      subscribeStatus = 403;
      yield* Effect.promise(() => stub().touch());
      yield* waitFor(async () => !(await stub().isRunning()));
      // A write's wait answers false rather than fail.
      assert.isFalse(
        yield* Effect.promise(() => stub().awaitRecord(URI, CID2)),
      );
    }),
  );

  it.live(
    "awaitRecord answers true once the runner indexes the write, and for a delete with cid null",
    () =>
      Effect.gen(function* () {
        const db = getDb(env);
        yield* Effect.promise(() => stub().touch());
        yield* waitFor(async () => socket !== undefined);
        assert.strictEqual(subscribes[0].searchParams.get("cursor"), "2");

        const written = yield* putFileRecord(ORG, SPACE, {
          name: "renamed.txt",
          blob: BLOB,
          uploadedBy: "did:plc:alice",
        }).pipe(Effect.provide(TestLayer));
        assert.deepStrictEqual(written, { uri: URI, cid: CID2, indexed: true });
        assert.strictEqual(
          (yield* Effect.promise(() => fileByUri(db, URI)))?.name,
          "renamed.txt",
        );

        recordExists = true;
        const deleted = yield* deleteFileRecord(ORG, SPACE).pipe(
          Effect.provide(TestLayer),
        );
        assert.deepStrictEqual(deleted, { indexed: true });
        assert.isUndefined(yield* Effect.promise(() => fileByUri(db, URI)));
        assert.strictEqual(yield* Effect.promise(() => stub().cursor()), 4);
        // Nothing re-opened the stream along the way.
        assert.strictEqual(subscribes.length, 1);
      }),
    30_000,
  );
});

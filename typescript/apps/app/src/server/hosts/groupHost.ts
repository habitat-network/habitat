import { DurableObject } from "cloudflare:workers";
import type { RunnerClient } from "@habitat-network/jetstream/effect";
import { Cause, Clock, Deferred, Effect, Exit, Fiber, Ref } from "effect";
import { deleteConnectedOrg, getDb, isConnectedOrg } from "@/db";
import { objectRuntime, type ObjectRuntime } from "@/server/effect/layers";
import { PdsSession, type HostRequest, type SessionStatus } from "./pdsSession";

// GroupHost holds one group's OAuth session, which an admin connected, and
// runs the group's stream: one Durable Object per group, named by the
// group's DID. Every call the app makes as the group goes through it (see
// PdsSession), and the stream reaches pear with that same session.
//
// The group's session is what makes it connected, so forgetting the session
// disconnects the group too, as if it had never been connected.
//
// The stream is best effort (see groupStream.ts). A request made against the
// group calls touch(), which starts the stream if it is stopped and returns
// at once; the stream closes itself IDLE after the last touch. Nothing waits
// for it but awaitRecord, which answers false rather than fail. The open
// outbound socket is what keeps the object resident meanwhile. It replaced
// OrgStream: same objects.
//
// The cursor lives in a SQL table rather than under a KV key, so it can be
// read and edited in the dashboard's Data Studio, which is making KV data
// read-only. Cursors saved under the old KV key are dropped rather than
// carried over: the stream replays from 0, which the sinks handle (they're
// idempotent), and the replay re-indexes everything in the at:space/ form.

const LEGACY_CURSOR_KEY = "cursor";

// The cursor is the one row of stream_cursor.
const CursorTable = {
  create:
    "CREATE TABLE IF NOT EXISTS stream_cursor (id INTEGER PRIMARY KEY CHECK (id = 1), seq INTEGER NOT NULL)",
  get: "SELECT seq FROM stream_cursor WHERE id = 1",
  set: "INSERT INTO stream_cursor (id, seq) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET seq = excluded.seq",
} as const;

// A stream that is running or starting.
interface Run {
  readonly fiber: Fiber.Fiber<void, unknown>;
  // The runner, once built; fails if the stream stops first.
  readonly runner: Deferred.Deferred<RunnerClient>;
}

export class GroupHost extends DurableObject<Env> {
  private readonly did: string;
  private readonly session: PdsSession;
  private readonly run: ObjectRuntime;
  private readonly lastUsed = Ref.makeUnsafe(0);
  private stream: Run | undefined;

  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    const did = ctx.id.name;
    if (!did) throw new Error("a GroupHost is named by its group's DID");
    this.did = did;
    this.session = new PdsSession(env, did, () =>
      deleteConnectedOrg(getDb(env), did),
    );
    this.run = objectRuntime(env);
    const storage = ctx.storage;
    void ctx.blockConcurrencyWhile(async () => {
      storage.sql.exec(CursorTable.create);
      await storage.delete(LEGACY_CURSOR_KEY);
    });
  }

  private getCursor(): number | undefined {
    const [row] = this.ctx.storage.sql
      .exec<{ seq: number }>(CursorTable.get)
      .toArray();
    return row?.seq;
  }

  private setCursor(seq: number): void {
    this.ctx.storage.sql.exec(CursorTable.set, seq);
  }

  send(req: HostRequest): Promise<Response> {
    return this.session.send(req);
  }

  status(): Promise<SessionStatus> {
    return this.session.status();
  }

  // touch marks the group as in use, and starts its stream if it's stopped
  // and the group is connected. It never waits for the stream.
  async touch(): Promise<void> {
    await this.run(
      "GroupHost.touch",
      Clock.currentTimeMillis.pipe(
        Effect.flatMap((now) => Ref.set(this.lastUsed, now)),
      ),
    );
    if (this.stream) return;
    if (!(await isConnectedOrg(getDb(this.env), this.did))) return;
    // Another call may have started it while D1 was read.
    this.stream ??= this.start();
  }

  // awaitRecord touches the group, then waits for its stream to index a
  // write: uri at cid, or deleted when cid is null. False when it wasn't
  // seen in time (the runner's write timeout) or there is no stream.
  async awaitRecord(uri: string, cid: string | null): Promise<boolean> {
    await this.touch();
    const stream = this.stream;
    if (!stream) return false;
    return this.run(
      "GroupHost.awaitRecord",
      Deferred.await(stream.runner).pipe(
        Effect.flatMap((runner) => runner.awaitIndexed(uri, cid ?? undefined)),
        Effect.as(true),
        // A stream that stops first (refused, failed, idle) won't index it.
        (wait) =>
          Effect.raceFirst(
            wait,
            Fiber.await(stream.fiber).pipe(Effect.as(false)),
          ),
        Effect.catchCause((cause) =>
          Effect.logWarning("write not observed").pipe(
            Effect.annotateLogs({ uri, reason: Cause.pretty(cause) }),
            Effect.as(false),
          ),
        ),
      ),
    );
  }

  // alarm only clears the keepalive alarm an older version of this object
  // scheduled: it is never set again, so this runs at most once per object.
  async alarm(): Promise<void> {}

  // cursor is the seq the stream resumes from, for diagnostics and tests.
  async cursor(): Promise<number | undefined> {
    return this.getCursor();
  }

  // isRunning reports whether a stream is open, for tests.
  isRunning(): boolean {
    return this.stream !== undefined;
  }

  // stopStream closes the stream now, as going idle does. The next touch()
  // starts it again.
  async stopStream(): Promise<void> {
    const stream = this.stream;
    this.stream = undefined;
    if (stream)
      await this.run("GroupHost.stopStream", Fiber.interrupt(stream.fiber));
  }

  // start runs the stream in a fiber of its own, until it goes idle, is
  // stopped, or fails. It is forgotten when it ends, so the next touch
  // builds it again with a fresh session: the group may have been
  // reconnected.
  private start(): Run {
    const { env, did, lastUsed } = this;
    const session = this.session;
    const getCursor = () => this.getCursor();
    const setCursor = (seq: number) => this.setCursor(seq);
    const runner = Deferred.makeUnsafe<RunnerClient>();
    const program = Effect.gen(function* () {
      // Loaded here rather than at the top so the Worker entry (which
      // exports GroupHost) doesn't pull in the sinks until a stream starts.
      const { appIndexer } = yield* Effect.promise(
        () => import("@/server/index/indexer"),
      );
      const { groupStream } = yield* Effect.promise(
        () => import("./groupStream"),
      );
      yield* groupStream({
        service: env.APP_HABITAT_URL,
        fetch: (input, init) => session.fetch(input, init),
        indexer: appIndexer(env),
        cursor: {
          get: async () => getCursor(),
          set: async (seq) => setCursor(seq),
        },
        lastUsed,
        runner,
      });
    }).pipe(
      Effect.onExit((exit) =>
        Effect.gen({ self: this }, function* () {
          if (Exit.isFailure(exit) && !Exit.hasInterrupts(exit)) {
            yield* Effect.logWarning("group stream stopped").pipe(
              Effect.annotateLogs({
                org: did,
                reason: Cause.pretty(exit.cause),
              }),
            );
          }
          // Waiters on a runner that was never built learn it's over.
          yield* Deferred.interrupt(runner);
          if (this.stream?.fiber === fiber) this.stream = undefined;
        }),
      ),
    );
    const fiber: Fiber.Fiber<void, unknown> = this.run.fork(
      "GroupHost.stream",
      program,
    );
    return { fiber, runner };
  }
}

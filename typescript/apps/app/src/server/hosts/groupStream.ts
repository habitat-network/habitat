import {
  type FetchHandler,
  JetstreamClient,
  type LexIndexer,
  RunnerClient,
  type StreamInfo,
  type Transport,
} from "@habitat-network/jetstream/effect";
import { Clock, Deferred, Duration, Effect, Ref, Schema } from "effect";

// The group's stream as one Effect: what GroupHost runs, in a scoped fiber,
// while members are active in the group (see groupHost.ts).
//
// It catches D1 up over getSnapshot from the saved cursor, then follows
// pear's network.habitat.space.subscribe live, and ends IDLE after the last
// touch. It has no retry loop of its own: a dropped socket, or pear ending
// it with ExpiredToken, is reconnected inside the jetstream client; anything
// that reconnecting can't fix ends the stream with StreamStopped, and it
// stays down until the next touch starts it again.

// How long without a touch before the stream is closed.
export const IDLE: Duration.Input = "5 minutes";

// StreamStopped: the stream ended on a failure reconnecting can't fix (a
// refused subscribe, a failed catch-up, a cursor that couldn't be saved).
export class StreamStopped extends Schema.TaggedError<StreamStopped>()(
  "StreamStopped",
  { message: Schema.String, cause: Schema.Defect() },
) {}

export interface GroupStreamOptions {
  // The origin of the group's host, whose stream this follows.
  readonly service: string;
  // The group's own session's fetch: no hop to another object.
  readonly fetch: FetchHandler;
  readonly indexer: LexIndexer;
  // Where the cursor is kept: the GroupHost's storage.
  readonly cursor: {
    readonly get: () => Promise<number | undefined>;
    readonly set: (seq: number) => Promise<void>;
  };
  // When a member last used the group, in Clock millis: touch() sets it.
  readonly lastUsed: Ref.Ref<number>;
  // Completed with the runner once it's built, for awaitRecord.
  readonly runner?: Deferred.Deferred<RunnerClient>;
  // How the WebSocket is opened. Default: an upgrade through fetch.
  readonly transport?: Transport;
  // Reconnect backoff, for tests.
  readonly reconnect?: { readonly base?: Duration.Input };
}

// groupStream follows the group's stream until IDLE passes without a touch
// (and then succeeds) or it fails in a way the client can't reconnect from.
export const groupStream = Effect.fn("groupStream")(function* (
  opts: GroupStreamOptions,
): Effect.fn.Return<void, StreamStopped> {
  // pear answers a cursor ahead of its log (the log was reset) with an
  // #info FutureCursor frame and carries on from its live tip, which would
  // skip every delete since: the stream starts over from 0, snapshot first.
  const future = yield* Deferred.make<StreamInfo>();
  const runner = new RunnerClient(
    new JetstreamClient({
      service: opts.service,
      mode: "spaces",
      fetch: opts.fetch,
      ...(opts.transport && { transport: opts.transport }),
      ...(opts.reconnect && { reconnect: opts.reconnect }),
    }),
    opts.indexer.sink(),
    {
      collections: opts.indexer.collections(),
      // A replay is a burst of events: write them a group at a time.
      batch: { size: 50, window: "20 millis" },
      // Saved only once the batch's D1 writes succeeded.
      cursor: {
        get: Effect.tryPromise(() => opts.cursor.get()),
        set: (seq) => Effect.tryPromise(() => opts.cursor.set(seq)),
      },
      onInfo: (info) => {
        if (info.name === "FutureCursor") {
          Deferred.doneUnsafe(future, Effect.succeed(info));
        }
      },
    },
  );
  if (opts.runner) yield* Deferred.succeed(opts.runner, runner);

  const follow = Effect.gen(function* () {
    const first = yield* Effect.raceFirst(
      runner.run({ snapshot: true }).pipe(Effect.as(undefined)),
      Deferred.await(future),
    );
    if (!first) return;
    yield* Effect.logWarning(
      "stream cursor is ahead of pear's log; replaying from 0",
    ).pipe(Effect.annotateLogs({ info: first.message ?? first.name }));
    yield* Effect.tryPromise(() => opts.cursor.set(0));
    yield* runner.run({ cursor: 0, snapshot: true });
  }).pipe(
    Effect.mapError(
      (cause) =>
        new StreamStopped({
          message: "message" in cause ? String(cause.message) : "stopped",
          cause,
        }),
    ),
  );

  yield* Effect.raceFirst(follow, untilIdle(opts.lastUsed));
});

// untilIdle ends IDLE after the last touch.
const untilIdle = Effect.fnUntraced(function* (lastUsed: Ref.Ref<number>) {
  const idle = Duration.toMillis(Duration.fromInputUnsafe(IDLE));
  for (;;) {
    const left =
      (yield* Ref.get(lastUsed)) + idle - (yield* Clock.currentTimeMillis);
    if (left <= 0) return;
    yield* Effect.sleep(Duration.millis(left));
  }
});

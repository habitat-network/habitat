import type { DidString } from "@atproto/syntax";
import { Context, Effect, Layer, Schema } from "effect";
import { AppEnv } from "@/server/effect/services";
import { messageOf } from "@/server/xrpc/errors";

// GroupHosts is the request side of the groups' streams: each runs in the
// group's GroupHost (./groupHost.ts). Both calls are best effort and never
// fail: the stream being stopped, failing or unreachable must not fail the
// request that touched it.
export class GroupHosts extends Context.Service<
  GroupHosts,
  {
    // touch marks org as in use and starts its stream if it's stopped. It
    // returns at once; a failure is logged.
    readonly touch: (org: DidString) => Effect.Effect<void>;
    // awaitRecord waits for org's stream to index uri at cid (deleted when
    // cid is null). False when it wasn't seen in time, there is no stream,
    // or the group's host couldn't be reached.
    readonly awaitRecord: (
      org: DidString,
      uri: string,
      cid: string | null,
    ) => Effect.Effect<boolean>;
    // reset stops org's stream and clears its cursor, so the stream replays
    // from 0 the next time it starts. Unlike the others it can fail: the
    // caller asked for it and needs to know it didn't happen.
    readonly reset: (
      org: DidString,
    ) => Effect.Effect<void, GroupHostUnreachable>;
  }
>()("app/GroupHosts") {
  static readonly layer = Layer.effect(
    GroupHosts,
    Effect.gen(function* () {
      const env = yield* AppEnv;
      const stub = (org: DidString) =>
        env.GROUP_HOST.get(env.GROUP_HOST.idFromName(org));
      const reach = <A>(org: DidString, call: () => Promise<A>) =>
        Effect.tryPromise({
          try: call,
          catch: (cause) =>
            new GroupHostUnreachable({ org, message: messageOf(cause), cause }),
        });
      return GroupHosts.of({
        touch: Effect.fn("GroupHosts.touch")(function* (org) {
          yield* reach(org, () => stub(org).touch()).pipe(
            Effect.catchTag("GroupHostUnreachable", (e) =>
              Effect.logWarning("touching the group's stream failed").pipe(
                Effect.annotateLogs({ org, reason: e.message }),
              ),
            ),
          );
        }),
        reset: Effect.fn("GroupHosts.reset")(function* (org) {
          yield* reach(org, () => stub(org).reset());
        }),
        awaitRecord: Effect.fn("GroupHosts.awaitRecord")(
          function* (org, uri, cid) {
            return yield* reach(org, () => stub(org).awaitRecord(uri, cid));
          },
          Effect.catchTag("GroupHostUnreachable", (e) =>
            Effect.logWarning("awaiting the group's stream failed").pipe(
              Effect.annotateLogs({ reason: e.message }),
              Effect.as(false),
            ),
          ),
        ),
      });
    }),
  );
}

// GroupHostUnreachable: the call to a group's Durable Object failed.
export class GroupHostUnreachable extends Schema.TaggedError<GroupHostUnreachable>()(
  "GroupHostUnreachable",
  { org: Schema.String, message: Schema.String, cause: Schema.Defect() },
) {}

import { assert, describe, it, layer } from "@effect/vitest";
import { Effect, Fiber, Layer } from "effect";
import { TestClock } from "effect/testing";
import { connectedOrgs } from "@/db/schema";
import { AppEnv, Database } from "@/server/effect/services";

const TestLayer = Database.layer.pipe(Layer.provideMerge(AppEnv.layer));

describe("effect harness", () => {
  it.effect("runs an Effect in workerd", () =>
    Effect.gen(function* () {
      assert.strictEqual(yield* Effect.succeed(1), 1);
    }),
  );

  it.effect("TestClock drives sleeps", () =>
    Effect.gen(function* () {
      const fiber = yield* Effect.forkChild(
        Effect.sleep("5 minutes").pipe(Effect.as("woke")),
      );
      yield* TestClock.adjust("5 minutes");
      assert.strictEqual(yield* Fiber.join(fiber), "woke");
    }),
  );

  it.effect("reaches D1 through the Database layer", () =>
    Effect.gen(function* () {
      const db = yield* Database;
      const rows = yield* Effect.promise(() => db.select().from(connectedOrgs));
      assert.deepStrictEqual(rows, []);
    }).pipe(Effect.provide(TestLayer)),
  );

  layer(TestLayer)("a shared layer", (it) => {
    it.effect("is built once for the block", () =>
      Effect.gen(function* () {
        const db = yield* Database;
        const env = yield* AppEnv;
        assert.isDefined(db);
        assert.isDefined(env.DB);
      }),
    );
  });
});

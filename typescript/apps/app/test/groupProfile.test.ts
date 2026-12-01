import { env } from "cloudflare:test";
import { Cause, Effect, Exit, Option } from "effect";
import { describe, expect, it, vi } from "vitest";
import { HabitatError, SessionExpired } from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import { readGroupProfile } from "@/server/groups";

const ORG = "did:web:org.example";
const MEMBER = "did:plc:alice";

// What reading the group's about record fails with, per test.
const held: { failure?: HabitatError | SessionExpired } = {};

vi.mock("@/server/spaceReads", async () => {
  const { Effect } = await import("effect");
  return {
    readRepoRecord: () => Effect.succeed(undefined),
    // readRepoRecordIfReadable itself turns a 4xx into undefined.
    readRepoRecordIfReadable: () =>
      held.failure
        ? Effect.fail(held.failure)
        : Effect.succeed({ displayName: "Org" }),
    listRepoRecords: () => Effect.succeed([]),
  };
});

const run = (failure?: HabitatError | SessionExpired) => {
  held.failure = failure;
  return Effect.runPromiseExit(
    readGroupProfile(MEMBER, ORG).pipe(
      Effect.provideService(AppEnv, env as Env),
    ),
  );
};

describe("readGroupProfile", () => {
  it("reads the group's name", async () => {
    const exit = await run();
    expect(Exit.isSuccess(exit) && exit.value.name).toBe("Org");
  });

  it("reports an expired session, so the member is signed out", async () => {
    const expired = new SessionExpired({ did: MEMBER, message: "no session" });
    const exit = await run(expired);
    expect(
      Exit.isFailure(exit) &&
        Option.getOrUndefined(Cause.findErrorOption(exit.cause)),
    ).toBe(expired);
  });

  it("shows no name when the group's host fails", async () => {
    const exit = await run(
      new HabitatError({
        nsid: "com.atproto.space.getRecord",
        status: 500,
        message: "internal error",
      }),
    );
    expect(Exit.isSuccess(exit) && exit.value).toEqual({
      name: null,
      description: null,
    });
  });
});

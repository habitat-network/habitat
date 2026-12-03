import { env } from "cloudflare:test";
import { Cause, Effect, Exit, Option } from "effect";
import { describe, expect, it } from "vitest";
import { HabitatError, SessionExpired } from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import { readGroupProfile } from "@/server/groups";
import { fakeSpaceReads } from "./fakeSpaceReads";

const ORG = "did:web:org.example";
const MEMBER = "did:plc:alice";

// The group's host answers its about record, or fails with failure.
const run = (failure?: HabitatError | SessionExpired) =>
  Effect.runPromiseExit(
    readGroupProfile(MEMBER, ORG).pipe(
      Effect.provide(
        fakeSpaceReads({
          getRecord: () =>
            failure
              ? Effect.fail(failure)
              : Effect.succeed({ displayName: "Org" }),
        }),
      ),
      Effect.provideService(AppEnv, env as Env),
    ),
  );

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
      avatarUrl: null,
    });
  });

  it("shows no name when the member may not read the profile", async () => {
    const exit = await run(
      new HabitatError({
        nsid: "com.atproto.space.authorizeSpaceSync",
        status: 403,
        error: "NotAuthorized",
        message: "not a reader",
      }),
    );
    expect(Exit.isSuccess(exit) && exit.value).toEqual({
      name: null,
      description: null,
      avatarUrl: null,
    });
  });
});

import { env } from "cloudflare:workers";
import { Effect, Layer } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import { getDb, isConnectedOrg, upsertConnectedOrg } from "@/db";
import { SIGN_IN_AGAIN } from "@/lib/connectors";
import { type AppError, userMessage } from "@/server/effect/errors";
import { Database, OAuth } from "@/server/effect/services";
import { disconnectGroup } from "@/server/group/connection";
import {
  ADMIN,
  done,
  FakeConnectors,
  MEMBER,
  ORG,
  refuse,
} from "./fakeConnectors";

const NOT_STOPPED =
  "The group's connectors couldn't be stopped, so it is still connected. Try again.";

// Disconnecting a group stops its connectors first. While they go on, the
// group stays as it was, so that an admin can come back and stop them.

let fake: FakeConnectors;
// What happened, in order.
let log: string[];

beforeEach(async () => {
  fake = new FakeConnectors();
  log = [];
  await upsertConnectedOrg(getDb(env), {
    orgDid: ORG,
    name: "Org",
    connectedBy: ADMIN,
  });
});

const isConnected = () => isConnectedOrg(getDb(env), ORG);

// disconnect answers "done", or what the page says went wrong.
const disconnect = (did = ADMIN, url?: string) =>
  Effect.runPromise(
    disconnectGroup(did, ORG).pipe(
      Effect.match({
        onSuccess: () => "done",
        onFailure: (e: AppError) => userMessage(e),
      }),
      Effect.provide(
        Layer.mergeAll(
          fake.layer(url === undefined ? {} : { APP_CONNECTORS_URL: url }),
          Layer.succeed(Database, getDb(env)),
          Layer.succeed(OAuth, {
            revoke: async (org: string) => void log.push(`revoke ${org}`),
          } as never),
        ),
      ),
    ),
  );

describe("disconnecting a group", () => {
  it("stops its connectors as the admin, before anything else", async () => {
    fake.answers.stop = async () => {
      expect(await isConnected()).toBe(true);
      log.push("stop");
      return done();
    };
    expect(await disconnect()).toBe("done");
    expect(log).toEqual(["stop", `revoke ${ORG}`]);
    expect(fake.asked).toEqual([
      { method: "stop", as: `user ${ADMIN}`, input: { org: ORG } },
    ]);
    expect(await isConnected()).toBe(false);
  });

  it("calls nothing where the deployment has no connectors", async () => {
    expect(await disconnect(ADMIN, "")).toBe("done");
    expect(fake.requests).toEqual([]);
    expect(await isConnected()).toBe(false);
  });

  it.each(["connectors.example", "https://"])(
    "changes nothing where the deployment misspells the service: %s",
    async (url) => {
      expect(await disconnect(ADMIN, url)).toBe(NOT_STOPPED);
      expect(fake.requests).toEqual([]);
      expect(log).toEqual([]);
      expect(await isConnected()).toBe(true);
    },
  );

  it("stops nothing for a member who is no admin", async () => {
    expect(await disconnect(MEMBER)).toBe(
      "Only an admin of this group can disconnect it.",
    );
    expect(fake.requests).toEqual([]);
  });

  it.each([
    ["can't be stopped", refuse("Unavailable", 503), NOT_STOPPED],
    ["are not the admin's to stop", refuse("Forbidden", 403), NOT_STOPPED],
    [
      "need a session with the permission",
      refuse("ScopeMissingError", 403),
      SIGN_IN_AGAIN,
    ],
  ])("changes nothing when its connectors %s", async (_, answer, sentence) => {
    fake.answers.stop = answer;
    expect(await disconnect()).toBe(sentence);
    // Neither the session nor the group's row, and it was tried once.
    expect(log).toEqual([]);
    expect(await isConnected()).toBe(true);
    expect(fake.asked).toHaveLength(1);
  });
});

import { env } from "cloudflare:test";
import { Effect, Layer } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import { getDb, upsertConnectedOrg } from "@/db";
import { connectedOrgs } from "@/db/schema";
import { HabitatError } from "@/server/effect/errors";
import {
  Database,
  Habitat,
  type HabitatService,
} from "@/server/effect/services";
import { groupNames } from "@/server/groups";

const ORG = "did:web:org.example";
const MEMBER = "did:plc:alice";

const noSpace = new HabitatError({
  nsid: "network.habitat.space.getRecord",
  status: 400,
  error: "SpaceNotFound",
  message: "space not found",
});

// A Habitat for a legacy group whose profile record holds `profileName`, or
// for an org.atgrp group whose about record holds `atgrpName`.
function habitatWith(
  profileName: string | null,
  atgrpName?: string,
): HabitatService {
  return {
    call: (
      _did: string,
      _nsid: string,
      _method: string,
      params: { collection: string },
    ) => {
      if (params.collection === "org.atgrp.about") {
        return atgrpName === undefined
          ? Effect.fail(noSpace)
          : Effect.succeed({ value: { displayName: atgrpName } });
      }
      return profileName === null
        ? Effect.die("profile unreadable")
        : Effect.succeed({ value: { name: profileName } });
    },
  } as unknown as HabitatService;
}

const run = (profileName: string | null, atgrpName?: string) =>
  Effect.runPromise(
    groupNames(MEMBER, [ORG]).pipe(
      Effect.provide(
        Layer.mergeAll(
          Layer.succeed(Database, getDb(env)),
          Layer.succeed(Habitat, habitatWith(profileName, atgrpName)),
        ),
      ),
    ),
  );

beforeEach(async () => {
  await getDb(env).delete(connectedOrgs);
  await upsertConnectedOrg(getDb(env), {
    orgDid: ORG,
    name: "Old name",
    connectedBy: MEMBER,
  });
});

describe("groupNames", () => {
  it("shows a renamed connected group's current profile name, not the name cached at connect time", async () => {
    const names = await run("New name");
    expect(names.get(ORG)).toEqual({ name: "New name", connected: true });
  });

  it("reads an org.atgrp group's name from its about record", async () => {
    const names = await run("Legacy name", "Atgrp name");
    expect(names.get(ORG)).toEqual({ name: "Atgrp name", connected: true });
  });

  it("falls back to the cached name when the profile has none", async () => {
    const names = await Effect.runPromise(
      groupNames(MEMBER, [ORG]).pipe(
        Effect.provide(
          Layer.mergeAll(
            Layer.succeed(Database, getDb(env)),
            Layer.succeed(Habitat, {
              call: (
                _did: string,
                _nsid: string,
                _method: string,
                params: { collection: string },
              ) =>
                params.collection === "org.atgrp.about"
                  ? Effect.fail(noSpace)
                  : Effect.succeed({ value: {} }),
            } as unknown as HabitatService),
          ),
        ),
      ),
    );
    expect(names.get(ORG)).toEqual({ name: "Old name", connected: true });
  });
});

import { env } from "cloudflare:test";
import { Effect, Layer } from "effect";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { getDb, upsertConnectedOrg } from "@/db";
import { connectedOrgs } from "@/db/schema";
import {
  Database,
  Habitat,
  type HabitatService,
} from "@/server/effect/services";
import { groupNames } from "@/server/groups";

const ORG = "did:web:org.example";
const MEMBER = "did:plc:alice";

// What the group's host holds, per test: the legacy profile's name (null for
// a profile that can't be read) and the org.atgrp about record's name
// (undefined for a group with no meta space).
const held: {
  profile: Record<string, unknown> | null;
  atgrp?: Record<string, unknown>;
} = {
  profile: null,
};

// Reads of a group's records go to its host with a space credential
// (see spaceReads.ts); here the host is a stub.
vi.mock("@/server/spaceReads", async () => {
  const { Effect } = await import("effect");
  const { HabitatError } = await import("@/server/effect/errors");
  return {
    readRepoRecord: () => Effect.succeed(undefined),
    readRepoRecordIfReadable: (
      _did: string,
      _space: string,
      _repo: string,
      collection: string,
    ) => {
      if (collection === "org.atgrp.about") {
        return Effect.succeed(held.atgrp);
      }
      return held.profile === null
        ? Effect.fail(
            new HabitatError({
              nsid: "com.atproto.space.getRecord",
              status: 500,
              message: "profile unreadable",
            }),
          )
        : Effect.succeed(held.profile);
    },
  };
});

const run = (profileName: string | null, atgrpName?: string) => {
  held.profile = profileName === null ? null : { name: profileName };
  held.atgrp = atgrpName === undefined ? undefined : { displayName: atgrpName };
  return Effect.runPromise(
    groupNames(MEMBER, [ORG]).pipe(
      Effect.provide(
        Layer.mergeAll(
          Layer.succeed(Database, getDb(env)),
          Layer.succeed(Habitat, {} as unknown as HabitatService),
        ),
      ),
    ),
  );
};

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
    held.profile = {};
    held.atgrp = undefined;
    const names = await Effect.runPromise(
      groupNames(MEMBER, [ORG]).pipe(
        Effect.provide(
          Layer.mergeAll(
            Layer.succeed(Database, getDb(env)),
            Layer.succeed(Habitat, {} as unknown as HabitatService),
          ),
        ),
      ),
    );
    expect(names.get(ORG)).toEqual({ name: "Old name", connected: true });
  });
});

import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import type { Actor } from "internal";
import { BadRequest } from "@/server/effect/errors";
import { currentMember } from "@/server/effect/services";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import { getProfiles as readProfiles } from "@/server/group/profile";

// MAX_DIDS caps one getProfiles call, so a page can't fan out unbounded
// profile reads.
const MAX_DIDS = 100;

// getProfiles is how the app shows anyone: their profile from Habitat's
// network.habitat.actor.getProfiles (readProfiles), which falls back to
// their Bluesky profile. With an org it checks the signed-in member belongs
// to it first; with an empty org it only needs someone signed in. Every DID asked for
// gets an entry, a bare { did } when nothing about them could be read.
export const getProfiles = createServerFn({ method: "GET" })
  .validator(orgInput({ dids: Schema.Array(Schema.String) }))
  .handler(({ data }) => {
    const read = Effect.fn("profiles.read")(function* (caller: DidString) {
      const dids = [...new Set(data.dids)];
      if (dids.length > MAX_DIDS) {
        return yield* new BadRequest({
          message: `At most ${MAX_DIDS} profiles at a time`,
        });
      }
      const profiles = yield* readProfiles(
        caller,
        dids,
        (data.org || undefined) as DidString | undefined,
      );
      return dids.map((did): Actor => {
        const p = profiles.get(did);
        return {
          did,
          handle: p?.handle && p.handle !== did ? p.handle : undefined,
          displayName: p?.displayName,
          avatar: p?.avatarUrl,
        };
      });
    });
    return data.org
      ? orgFn("profiles.get", function* ({ did }) {
          return yield* read(did);
        })({ data })
      : runEffect("profiles.get", Effect.flatMap(currentMember, read));
  });

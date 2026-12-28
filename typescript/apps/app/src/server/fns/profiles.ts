import { createServerFn } from "@tanstack/react-start";
import { Schema } from "effect";
import type { Actor } from "internal";
import { BadRequest } from "@/server/effect/errors";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { getProfiles as readProfiles } from "@/server/group/profile";

// MAX_DIDS caps one getProfiles call, so a page can't fan out unbounded
// profile reads.
const MAX_DIDS = 100;

// getProfiles is how the app shows anyone in a group: their profile from
// the group host's network.habitat.actor.getProfiles (readProfiles), which
// falls back to their Bluesky profile. Every DID asked for gets an entry, a
// bare { did } when nothing about them could be read.
export const getProfiles = createServerFn({ method: "GET" })
  .validator(orgInput({ dids: Schema.Array(Schema.String) }))
  .handler(
    orgFn("profiles.get", function* ({ did: caller, org }, data) {
      const dids = [...new Set(data.dids)];
      if (dids.length > MAX_DIDS) {
        return yield* new BadRequest({
          message: `At most ${MAX_DIDS} profiles at a time`,
        });
      }
      const profiles = yield* readProfiles(caller, dids, org);
      return dids.map((did): Actor => {
        const p = profiles.get(did);
        return {
          did,
          handle: p?.handle && p.handle !== did ? p.handle : undefined,
          displayName: p?.displayName,
          avatar: p?.avatarUrl,
        };
      });
    }),
  );

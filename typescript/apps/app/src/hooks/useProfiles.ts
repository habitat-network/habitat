import { useCallback, useMemo } from "react";
import { queryOptions, useQueries } from "@tanstack/react-query";
import {
  create,
  keyResolver,
  windowedFiniteBatchScheduler,
  type Batcher,
} from "@yornaath/batshit";
import type { Actor } from "internal";
import { getProfiles } from "@/server/fns/profiles";

// Habitat server that resolves identities bsky's public API doesn't know.
// VITE_HABITAT_DOMAIN is only set by moon's dev task (moon.yml), pointing at
// local pear — the only server that knows local handles. Production builds
// leave it unset, so callers fall back to their own default.
export const identityResolverUrl = import.meta.env.VITE_HABITAT_DOMAIN
  ? `https://${import.meta.env.VITE_HABITAT_DOMAIN}`
  : undefined;

// getProfiles takes at most this many DIDs per call.
const MAX_BATCH = 100;

// One batcher per group ("" outside one): every profile asked for within a
// few milliseconds, across components, goes into one getProfiles call.
const batchers = new Map<string, Batcher<Actor[], string, Actor | undefined>>();

function batcherFor(org: string) {
  let batcher = batchers.get(org);
  if (!batcher) {
    batcher = create({
      name: `profiles:${org}`,
      fetcher: (dids: string[]) => getProfiles({ data: { org, dids } }),
      resolver: keyResolver("did"),
      scheduler: windowedFiniteBatchScheduler({
        windowMs: 10,
        maxBatchSize: MAX_BATCH,
      }),
    });
    batchers.set(org, batcher);
  }
  return batcher;
}

// profileQuery is one person's profile, read through Habitat's getProfiles
// (which falls back to their Bluesky profile, then their handle), batched
// with every other profile asked for at the same time. org is the group
// they're shown in, or null outside one.
export const profileQuery = (org: string | null, did: string) =>
  queryOptions({
    queryKey: ["profile", org ?? "", did],
    queryFn: async (): Promise<Actor> =>
      (await batcherFor(org ?? "").fetch(did)) ?? { did },
    staleTime: 5 * 60 * 1000,
  });

// useProfiles reads the profiles of the people a component shows, one query
// each. Until a profile loads (or if it can't be read), the lookup returns a
// bare { did }, which components show as the DID.
export function useProfiles(
  org: string | null,
  dids: readonly string[],
): (did: string) => Actor {
  const unique = useMemo(() => [...new Set(dids)], [dids]);
  const byDid = useQueries({
    queries: unique.map((did) => profileQuery(org, did)),
    combine: (results) =>
      new Map(
        results.flatMap((r) => (r.data ? [[r.data.did, r.data] as const] : [])),
      ),
  });
  return useCallback((did: string) => byDid.get(did) ?? { did }, [byDid]);
}

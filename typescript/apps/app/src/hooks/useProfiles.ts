import { useCallback, useMemo } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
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
const BATCH = 100;

// useProfiles reads the profiles of the people a component shows through
// Habitat's getProfiles, which falls back to their Bluesky profile and then
// their handle. org is the group they're shown in, or null outside one.
// Until a profile loads (or if it can't be read), the lookup returns a
// bare { did }, which components show as the DID.
export function useProfiles(
  org: string | null,
  dids: readonly string[],
): (did: string) => Actor {
  // Deduped and sorted so the query key doesn't depend on order or repeats.
  const key = useMemo(() => [...new Set(dids)].sort(), [dids]);
  const { data } = useQuery({
    queryKey: ["profiles", org ?? "", key],
    queryFn: async () => {
      const batches: string[][] = [];
      for (let i = 0; i < key.length; i += BATCH) {
        batches.push(key.slice(i, i + BATCH));
      }
      const results = await Promise.all(
        batches.map((batch) =>
          getProfiles({ data: { org: org ?? "", dids: batch } }),
        ),
      );
      return results.flat();
    },
    enabled: key.length > 0,
    staleTime: 5 * 60 * 1000,
    // Keep showing the profiles already read while a grown list loads.
    placeholderData: keepPreviousData,
  });
  const byDid = useMemo(
    () => new Map((data ?? []).map((a) => [a.did, a])),
    [data],
  );
  return useCallback((did: string) => byDid.get(did) ?? { did }, [byDid]);
}

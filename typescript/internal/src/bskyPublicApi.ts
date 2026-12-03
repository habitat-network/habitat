import { Actor } from "./types/Actor";

const PUBLIC_BSKY_API = "https://public.api.bsky.app";

// looksResolvable is whether q could be a whole handle or DID, the only
// inputs resolveIdentity can answer. Partial input ("ali") skips the call.
function looksResolvable(q: string): boolean {
  return q.startsWith("did:") || /^[^.\s]+(\.[^.\s]+)+$/.test(q);
}

// searchActorsTypeahead suggests accounts for a partial handle or name from
// bsky's public AppView. A query that is a whole handle or DID is also
// resolved through Habitat, so accounts bsky doesn't index (did:web members
// of a Habitat instance) still show up. Throws if the AppView search fails.
export async function searchActorsTypeahead(
  q: string,
  {
    identityResolverUrl,
    limit = 8,
    signal,
  }: {
    limit?: number;
    identityResolverUrl?: string;
    signal?: AbortSignal;
  } = {},
): Promise<Actor[]> {
  const query = q.trim().replace(/^@/, "");
  if (!query) return [];
  const params = new URLSearchParams({ q: query, limit: String(limit) });
  const resolve = looksResolvable(query)
    ? fetch(
        `${identityResolverUrl || "https://pear.habitat.network"}/xrpc/com.atproto.identity.resolveIdentity?${new URLSearchParams({ identifier: query })}`,
        { signal },
      ).catch(() => undefined)
    : Promise.resolve(undefined);
  const [searchResp, resolveResp] = await Promise.all([
    fetch(
      `${PUBLIC_BSKY_API}/xrpc/app.bsky.actor.searchActorsTypeahead?${params}`,
      { signal },
    ),
    resolve,
  ]);
  if (!searchResp.ok) {
    throw new Error(`searchActorsTypeahead: ${searchResp.status}`);
  }
  const { actors = [] }: { actors?: Actor[] } = await searchResp.json();
  if (resolveResp?.ok) {
    const { did, handle } = await resolveResp.json();
    if (did && !actors.some((a) => a.did === did)) {
      actors.push({ did, handle });
    }
  }
  return actors;
}

export async function getProfiles(dids: string[]): Promise<Actor[]> {
  if (dids.length === 0) return [];
  const params = new URLSearchParams();
  dids.forEach((d) => params.append("actors", d));
  const res = await fetch(
    `${PUBLIC_BSKY_API}/xrpc/app.bsky.actor.getProfiles?${params}`,
  );
  const { profiles } = await res.json();
  return profiles ?? [];
}

export async function getProfile(did: string): Promise<Actor> {
  const params = new URLSearchParams({ actor: did });
  const res = await fetch(
    `${PUBLIC_BSKY_API}/xrpc/app.bsky.actor.getProfile?${params}`,
  );
  if (res.status !== 200) {
    return { did };
  }
  return res.json();
}

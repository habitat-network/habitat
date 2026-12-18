import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import { Xrpc } from "@/server/xrpc/client";

// providerOf is pear's view of provider for org, as did lists it: whether
// the org's own OAuth client, or Habitat's, is there to connect it with.
// Clients are pear's to keep (its client page), never the app's: the app
// only sends people to pear's consent and connection pages.
const providerOf = (did: DidString, org: DidString, provider: string) =>
  Effect.gen(function* () {
    const pear = (yield* Xrpc).asUser(did).atHost;
    const { providers } = yield* pear.call(
      network.habitat.credential.listProviders.main,
      { params: { org } },
    );
    return providers.find((p) => p.id === provider);
  });

// orgCanConnect reports whether pear can connect provider for org now
// (the org's own connection).
export const orgCanConnect = (
  did: DidString,
  org: DidString,
  provider: string,
) =>
  providerOf(did, org, provider).pipe(
    Effect.map((p) => p?.orgAvailable ?? false),
  );

// memberCanConnect reports whether pear can connect a member's own
// connection to provider in org now.
export const memberCanConnect = (
  did: DidString,
  org: DidString,
  provider: string,
) =>
  providerOf(did, org, provider).pipe(Effect.map((p) => p?.available ?? false));

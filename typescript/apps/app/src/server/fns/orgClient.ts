import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import { Xrpc } from "@/server/xrpc/client";

// orgCanConnect reports whether pear can connect provider for org now:
// whether the org's own OAuth client, or Habitat's, is there for it.
// Clients are pear's to keep (its client page), never the app's: the app
// only sends the admin to pear's consent page.
export const orgCanConnect = (
  did: DidString,
  org: DidString,
  provider: string,
) =>
  Effect.gen(function* () {
    const pear = (yield* Xrpc).asUser(did).atHost;
    const { providers } = yield* pear.call(
      network.habitat.credential.listProviders.main,
      { params: { org } },
    );
    return providers.find((p) => p.id === provider)?.orgAvailable ?? false;
  });

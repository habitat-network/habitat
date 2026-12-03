import type { OAuthSession } from "@atproto/oauth-client";
import type { DidString } from "@atproto/syntax";

// OAuthAppState rides through the OAuth round-trip in the `state` param and
// tells /oauth/callback which flow just finished: a member signing in, a
// signed-in member connecting a group (its session is theirs, and every
// request the app makes as the group on their behalf goes through it), or a
// member creating an org.atgrp group (prompt=create), which connects them
// to it as well.
export type OAuthAppState =
  | { kind: "member" }
  | { kind: "org"; orgDid: string; memberDid: DidString }
  | { kind: "create"; memberDid: DidString };

// instanceProxy returns the Atproto-Proxy target that routes a Habitat
// method (network.habitat.*) from the session's own server to this app's
// Habitat instance, or undefined when the session already talks to the
// instance. A member whose account lives on another PDS (such as the spaces
// alpha PDS) signs in there rather than at pear, and their PDS would answer
// those methods with "No service configured" unless told where to proxy them.
export function instanceProxy(
  session: Pick<OAuthSession, "serverMetadata">,
  env: Pick<Env, "APP_HABITAT_URL">,
  nsid: string,
): string | undefined {
  if (!nsid.startsWith("network.habitat.")) return undefined;
  // Without either there is nothing to route by; send the call as is.
  const issuer = session.serverMetadata?.issuer;
  if (!issuer || !env.APP_HABITAT_URL) return undefined;
  const instance = new URL(env.APP_HABITAT_URL);
  if (new URL(issuer).origin === instance.origin) return undefined;
  return `did:web:${instance.host}#atgrp`;
}

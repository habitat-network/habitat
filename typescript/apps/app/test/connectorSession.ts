import { env } from "cloudflare:workers";
import { JoseKey } from "@atproto/jwk-jose";
import type { Session } from "@atproto/oauth-client";
import {
  connectorClientScope,
  connectorSpec,
  type ConnectorId,
} from "@/server/connectors/catalog";
import { connectorSessions } from "@/server/oauth";

// storeConnectorSession stores a connector's session for a group, by default
// with everything the connector asks for.
export async function storeConnectorSession(
  id: ConnectorId,
  org: string,
  {
    scope = connectorClientScope(connectorSpec(id)),
    access = `access-${id}`,
  } = {},
) {
  await connectorSessions(env, id).set(org, {
    dpopKey: await JoseKey.generate(["ES256"]),
    authMethod: { method: "none" },
    tokenSet: {
      iss: env.APP_HABITAT_URL,
      sub: org,
      aud: env.APP_HABITAT_URL,
      scope,
      access_token: access,
      token_type: "DPoP",
    },
  } as Session);
}

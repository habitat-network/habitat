import { env } from "cloudflare:workers";
import { JoseKey } from "@atproto/jwk-jose";
import type { Session, SessionStore } from "@atproto/oauth-client";
import { describe, expect, it } from "vitest";
import { Route } from "@/routes/oauth.connectors.$id.client-metadata[.]json";
import {
  ALL_CONNECTORS,
  connectorClientScope,
  connectorSpec,
  enabledConnectors,
} from "@/server/connectors/catalog";
import {
  connectorClientMetadata,
  createConnectorOAuthClient,
} from "@/server/oauth";

// Each connector is an OAuth client of its own, apart from the app's.

const config = { APP_BASE_URL: "https://app.test", APP_CONNECTORS: "slack" };

// The metadata route's answer for /oauth/connectors/<id>/client-metadata.json.
function serve(id: string): Response {
  const handlers = Route.options.server!.handlers as unknown as {
    GET: (ctx: { params: { id: string } }) => Response;
  };
  return handlers.GET({ params: { id } });
}

describe("connectorClientMetadata", () => {
  it("names the connector's own client ID, name and scope", () => {
    const metadata = connectorClientMetadata(config, "gong");
    expect(metadata).toMatchObject({
      client_id: "https://app.test/oauth/connectors/gong/client-metadata.json",
      client_name: "Habitat Gong connector",
      redirect_uris: ["https://app.test/oauth/callback"],
      scope: connectorClientScope(connectorSpec("gong")),
    });
  });
});

describe("the client metadata route", () => {
  it("serves every connector, run by the deployment or not", async () => {
    const enabled = enabledConnectors(env.APP_CONNECTORS).map((c) => c.id);
    expect(enabled).not.toContain("gong");
    for (const { id } of ALL_CONNECTORS) {
      const res = serve(id);
      expect(res.status).toBe(200);
      expect(await res.json()).toEqual(connectorClientMetadata(env, id));
    }
  });

  it("is 404 for a connector there is none of", () => {
    expect(serve("nope").status).toBe(404);
  });
});

describe("createConnectorOAuthClient", () => {
  it("keeps sessions in the store it is given", async () => {
    const did = "did:plc:abcdefghijklmnopqrstuvwx";
    const session = {
      dpopKey: await JoseKey.generate(["ES256"]),
      authMethod: { method: "none" },
      tokenSet: {
        iss: "https://pear.test",
        sub: did,
        aud: "https://pear.test",
        scope: "atproto",
        access_token: "access",
        token_type: "DPoP",
      },
    } as Session;
    const read: string[] = [];
    const store: SessionStore = {
      get: (key) => {
        read.push(key);
        return session;
      },
      set: () => {},
      del: () => {},
    };
    const client = createConnectorOAuthClient(env, "slack", store);
    await expect(client.sessionGetter.get(did)).resolves.toBe(session);
    expect(read).toEqual([did]);
  });
});

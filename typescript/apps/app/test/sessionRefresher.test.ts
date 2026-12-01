import { env } from "cloudflare:workers";
import { JoseKey } from "@atproto/jwk-jose";
import type { Session } from "@atproto/oauth-client";
import { beforeEach, describe, expect, it } from "vitest";
import { getDb } from "@/db";
import { oauthSessions } from "@/db/schema";
import { sessionStore } from "@/server/oauth";
import { sessionNeedsRefresh } from "internal/oauthClient";

const DID = "did:web:org.example";

async function session(expiresInMs: number, refresh = true): Promise<Session> {
  return {
    dpopKey: await JoseKey.generate(["ES256"]),
    authMethod: { method: "none" },
    tokenSet: {
      iss: "https://pear.example",
      sub: DID,
      aud: "https://pear.example",
      scope: "atproto",
      access_token: "access",
      refresh_token: refresh ? "refresh" : undefined,
      token_type: "DPoP",
      expires_at: new Date(Date.now() + expiresInMs).toISOString(),
    },
  } as Session;
}

describe("sessionNeedsRefresh", () => {
  it("is true only for a token about to expire that can be refreshed", async () => {
    expect(sessionNeedsRefresh(await session(5_000))).toBe(true);
    expect(sessionNeedsRefresh(await session(-1_000))).toBe(true);
    expect(sessionNeedsRefresh(await session(10 * 60_000))).toBe(false);
    expect(sessionNeedsRefresh(await session(5_000, false))).toBe(false);
  });
});

describe("SessionRefresher", () => {
  const stub = () =>
    env.SESSION_REFRESHER.get(env.SESSION_REFRESHER.idFromName(`|${DID}`));

  beforeEach(async () => {
    await getDb(env).delete(oauthSessions);
  });

  it("leaves a missing session alone", async () => {
    await expect(stub().refresh(DID, null)).resolves.toBeUndefined();
  });

  it("leaves a session that isn't about to expire alone", async () => {
    const fresh = await session(10 * 60_000);
    await sessionStore(env).set(DID, fresh);
    await stub().refresh(DID, null);
    const stored = await sessionStore(env).get(DID);
    expect(stored?.tokenSet.access_token).toBe("access");
    expect(stored?.tokenSet.refresh_token).toBe("refresh");
  });
});

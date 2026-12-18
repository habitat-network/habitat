import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { describe, expect, it } from "vitest";
import {
  connectorScopes,
  covers,
  enabledConnectors,
} from "@/server/connectors/catalog";
import { memberConnectUrl } from "@/server/connectors/memberConnect";
import { memberCanConnect, orgCanConnect } from "@/server/fns/orgClient";
import { fakeXrpc, type FakeRequest } from "./fakeXrpc";

const ORG = "did:web:org.example" as DidString;
const ALICE = "did:plc:alice" as DidString;

describe("the Notion connector in the catalog", () => {
  const notion = enabledConnectors("notion")[0]!;

  it("asks for notion.com, proxy only, and reads with members' connections", () => {
    expect(notion.memberConnections).toBe(true);
    expect(connectorScopes([notion])).toEqual([
      "credential:notion.com?action=proxy",
    ]);
    expect(covers("atproto credential:notion.com?action=proxy", notion)).toBe(
      true,
    );
  });

  it("is listed only when the deployment names it", () => {
    expect(enabledConnectors("slack,drive").map((c) => c.id)).not.toContain(
      "notion",
    );
  });
});

describe("memberConnectUrl", () => {
  it("is pear's connection page for the member's own shared connection", () => {
    const url = new URL(
      memberConnectUrl({
        habitatUrl: "https://pear.example/",
        provider: "notion.com",
        org: ORG,
        clientId: "https://app.example/oauth/client-metadata.json",
        returnTo: `https://app.example/g/${ORG}/connectors`,
        member: ALICE,
        share: true,
      }),
    );
    expect(url.origin + url.pathname).toBe(
      "https://pear.example/ui/connections/connect",
    );
    expect(Object.fromEntries(url.searchParams)).toEqual({
      provider: "notion.com",
      org: ORG,
      owner: "member",
      share: "1",
      client_id: "https://app.example/oauth/client-metadata.json",
      return_to: `https://app.example/g/${ORG}/connectors`,
      login_hint: ALICE,
    });
  });

  it("leaves share out when not asked", () => {
    const url = new URL(
      memberConnectUrl({
        habitatUrl: "https://pear.example",
        provider: "notion.com",
        org: ORG,
        clientId: "c",
        returnTo: "r",
        member: ALICE,
        share: false,
      }),
    );
    expect(url.searchParams.has("share")).toBe(false);
  });
});

describe("provider availability", () => {
  const providers = (req: FakeRequest) => {
    expect(req).toMatchObject({ as: "user", did: ALICE });
    expect(req.path).toContain("network.habitat.credential.listProviders");
    return Response.json({
      providers: [
        {
          id: "notion.com",
          name: "Notion",
          connect: "redirect",
          mcp: false,
          available: true,
          orgConnect: "redirect",
          orgAvailable: false,
        },
      ],
    });
  };
  const run = <A, E>(effect: Effect.Effect<A, E, never>) =>
    Effect.runPromise(effect);

  it("reads a member's availability apart from the org's", async () => {
    const layer = fakeXrpc(providers);
    expect(
      await run(
        memberCanConnect(ALICE, ORG, "notion.com").pipe(Effect.provide(layer)),
      ),
    ).toBe(true);
    expect(
      await run(
        orgCanConnect(ALICE, ORG, "notion.com").pipe(Effect.provide(layer)),
      ),
    ).toBe(false);
  });

  it("is false for a provider pear doesn't list", async () => {
    expect(
      await run(
        memberCanConnect(ALICE, ORG, "nope.example").pipe(
          Effect.provide(fakeXrpc(providers)),
        ),
      ),
    ).toBe(false);
  });
});

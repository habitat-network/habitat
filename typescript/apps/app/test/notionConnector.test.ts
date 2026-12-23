import type { DidString } from "@atproto/syntax";
import { Effect, Layer } from "effect";
import { describe, expect, it } from "vitest";
import type { Hosted, Work } from "@/server/connectors/host";
import {
  connectorScopes,
  covers,
  enabledConnectors,
} from "@/server/connectors/catalog";
import { memberConnectUrl } from "@/server/connectors/memberConnect";
import { setMemberShared } from "@/server/fns/connectorShared";
import { AppEnv } from "@/server/effect/services";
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

  it("names another host to sign in at only when given one", () => {
    const url = (loginHost?: string) =>
      new URL(
        memberConnectUrl({
          habitatUrl: "https://pear.example",
          provider: "salesforce.com",
          org: ORG,
          clientId: "c",
          returnTo: "r",
          member: ALICE,
          share: true,
          loginHost,
        }),
      );
    expect(url("test.salesforce.com").searchParams.get("login_host")).toBe(
      "test.salesforce.com",
    );
    expect(url().searchParams.has("login_host")).toBe(false);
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

describe("setMemberShared", () => {
  const SYNC: Work<unknown>[] = [{ lane: "content", body: { t: "sync" } }];
  const syncStart = () => SYNC;

  // A pear that records setShared calls, and a hosted connector that
  // records what it is given to enqueue.
  function setup(opts: {
    running: boolean;
    pearFails?: boolean;
    queueFails?: boolean;
  }) {
    const log: string[] = [];
    const hosted = {
      id: "notion",
      registryOf: () => ({
        hasGroup: async (org: string) => {
          expect(org).toBe(ORG);
          return opts.running;
        },
      }),
      enqueue: async (_env: Env, org: DidString, work: unknown[]) => {
        if (opts.queueFails) throw new Error("queue down");
        log.push(`enqueue ${org} ${JSON.stringify(work)}`);
      },
    } as unknown as Hosted<unknown>;
    const pear = fakeXrpc(async (req) => {
      expect(req).toMatchObject({ as: "user", did: ALICE });
      expect(req.path).toContain("network.habitat.credential.setShared");
      log.push(`setShared ${req.init.body as string}`);
      if (opts.pearFails) {
        return Response.json(
          { error: "ConnectionNotFound", message: "no such connection" },
          { status: 400 },
        );
      }
      return Response.json({});
    });
    const run = (shared: boolean) =>
      Effect.runPromise(
        setMemberShared(hosted, ALICE, ORG, "conn-1", shared, syncStart).pipe(
          Effect.provide(Layer.merge(pear, Layer.succeed(AppEnv, {} as Env))),
        ),
      );
    return { log, run };
  }

  it.each([true, false])(
    "syncs the connector at once after pear sets shared to %s",
    async (shared) => {
      const { log, run } = setup({ running: true });
      expect(await run(shared)).toEqual({ shared });
      expect(log).toEqual([
        `setShared ${JSON.stringify({ org: ORG, id: "conn-1", shared })}`,
        `enqueue ${ORG} ${JSON.stringify(SYNC)}`,
      ]);
    },
  );

  it("only sets shared when the group doesn't run the connector", async () => {
    const { log, run } = setup({ running: false });
    expect(await run(true)).toEqual({ shared: true });
    expect(log).toHaveLength(1);
    expect(log[0]).toMatch(/^setShared /);
  });

  it("reports the change made when the sync can't be queued", async () => {
    const { log, run } = setup({ running: true, queueFails: true });
    expect(await run(false)).toEqual({ shared: false });
    expect(log).toHaveLength(1);
  });

  it("doesn't sync when pear refuses the change", async () => {
    const { log, run } = setup({ running: true, pearFails: true });
    await expect(run(true)).rejects.toThrow();
    expect(log).toHaveLength(1);
  });
});

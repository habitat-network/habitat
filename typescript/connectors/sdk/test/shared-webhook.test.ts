import { describe, expect, it, vi } from "vitest";

import {
  listUsableConnections,
  parseUsableConnections,
  sharedWebhookAccount,
} from "../src/credentials.ts";
import { routeSharedWebhook } from "../src/shared-webhook.ts";
import type { FetchHandler } from "../src/pear.ts";

describe("parseUsableConnections", () => {
  it("reads listUsable's connections, with how their webhooks are routed", () => {
    expect(
      parseUsableConnections({
        connections: [
          {
            id: "c1",
            provider: "slack.com",
            status: "active",
            actions: ["proxy", "verify", 7],
            webhookAccount: "T1",
            habitatApp: true,
          },
          {
            id: "c2",
            provider: "notion.com",
            member: "did:plc:m",
            account: "m@x.com",
          },
          { id: 3, provider: "bad" },
          { provider: "no-id" },
        ],
      }),
    ).toEqual([
      {
        id: "c1",
        provider: "slack.com",
        status: "active",
        actions: ["proxy", "verify"],
        webhookAccount: "T1",
        habitatApp: true,
      },
      {
        id: "c2",
        provider: "notion.com",
        member: "did:plc:m",
        account: "m@x.com",
      },
    ]);
    expect(parseUsableConnections(undefined)).toEqual([]);
    expect(parseUsableConnections({ connections: "no" })).toEqual([]);
  });

  it("asks pear as the group, by GET", async () => {
    const seen: { path: string; method?: string }[] = [];
    const pear: FetchHandler = async (path, init) => {
      seen.push({ path, method: init.method });
      return Response.json({
        connections: [{ id: "c1", provider: "slack.com" }],
      });
    };
    expect(await listUsableConnections(pear)).toEqual([{ id: "c1", provider: "slack.com" }]);
    expect(seen).toEqual([{ path: "/xrpc/network.habitat.credential.listUsable", method: "GET" }]);
  });
});

describe("sharedWebhookAccount", () => {
  const conns = [
    {
      id: "habitat",
      provider: "slack.com",
      webhookAccount: "T1",
      habitatApp: true,
    },
    { id: "own", provider: "slack.com", webhookAccount: "T2" },
    { id: "none", provider: "slack.com", habitatApp: true },
  ];

  it("is the connection's account when it signed in through Habitat's app", () => {
    expect(sharedWebhookAccount(conns, "habitat")).toBe("T1");
  });

  it("is null for the org's own app, whose webhooks come to the group's own URL", () => {
    expect(sharedWebhookAccount(conns, "own")).toBeNull();
  });

  it("is null when the webhooks name no account, or the connection is gone", () => {
    expect(sharedWebhookAccount(conns, "none")).toBeNull();
    expect(sharedWebhookAccount(conns, "gone")).toBeNull();
  });
});

describe("routeSharedWebhook", () => {
  function deliverer(results: Record<string, boolean | Error>) {
    const delivered: string[] = [];
    const deliver = async (group: string) => {
      const r = results[group];
      if (r instanceof Error) throw r;
      if (r) delivered.push(group);
      return r ?? false;
    };
    return { delivered, deliver };
  }

  it("delivers to every group whose connection verifies it", async () => {
    const { delivered, deliver } = deliverer({ a: true, b: true });
    const res = await routeSharedWebhook({
      account: "T1",
      groups: async (account) => (account === "T1" ? ["a", "b"] : []),
      deliver,
    });
    expect(res.status).toBe(200);
    expect(delivered).toEqual(["a", "b"]);
  });

  it("delivers only where the group's connection verifies it", async () => {
    const { delivered, deliver } = deliverer({ a: false, b: true });
    const res = await routeSharedWebhook({
      account: "T1",
      groups: async () => ["a", "b"],
      deliver,
    });
    expect(res.status).toBe(200);
    expect(delivered).toEqual(["b"]);
  });

  it("refuses what no group's connection verifies", async () => {
    const { delivered, deliver } = deliverer({ a: false });
    const res = await routeSharedWebhook({
      account: "T1",
      groups: async () => ["a"],
      deliver,
    });
    expect(res.status).toBe(401);
    expect(delivered).toEqual([]);
  });

  it("asks for a retry when verification is unavailable and nothing was delivered", async () => {
    const { deliver } = deliverer({ a: new Error("pear down"), b: false });
    const res = await routeSharedWebhook({
      account: "T1",
      groups: async () => ["a", "b"],
      deliver,
    });
    expect(res.status).toBe(503);
  });

  it("still answers 200 when one group delivered and another was unavailable", async () => {
    const { delivered, deliver } = deliverer({
      a: new Error("pear down"),
      b: true,
    });
    const res = await routeSharedWebhook({
      account: "T1",
      groups: async () => ["a", "b"],
      deliver,
    });
    expect(res.status).toBe(200);
    expect(delivered).toEqual(["b"]);
  });

  // A source disables a shared app's webhooks after enough failures, which
  // would cut off every org: events for no connected group are accepted
  // and dropped.
  it("accepts and drops events for an account no group has, or that name none", async () => {
    const { delivered, deliver } = deliverer({});
    for (const account of ["T9", undefined]) {
      const res = await routeSharedWebhook({
        account,
        groups: async () => [],
        deliver,
      });
      expect(res.status).toBe(200);
    }
    expect(delivered).toEqual([]);
  });

  describe("backfill", () => {
    it("backfills once and routes when the account is unknown", async () => {
      const { delivered, deliver } = deliverer({ a: true });
      const groups = vi.fn().mockResolvedValueOnce([]).mockResolvedValueOnce(["a"]);
      const backfill = vi.fn().mockResolvedValue(undefined);
      const res = await routeSharedWebhook({
        account: "T1",
        groups,
        backfill,
        deliver,
      });
      expect(backfill).toHaveBeenCalledTimes(1);
      expect(res.status).toBe(200);
      expect(delivered).toEqual(["a"]);
    });

    it("does not backfill when the account has groups", async () => {
      const { deliver } = deliverer({ a: true });
      const backfill = vi.fn();
      await routeSharedWebhook({
        account: "T1",
        groups: async () => ["a"],
        backfill,
        deliver,
      });
      expect(backfill).not.toHaveBeenCalled();
    });

    it("does not backfill for an event that names no account", async () => {
      const { deliver } = deliverer({});
      const backfill = vi.fn();
      await routeSharedWebhook({
        account: undefined,
        groups: async () => [],
        backfill,
        deliver,
      });
      expect(backfill).not.toHaveBeenCalled();
    });

    it("answers 200 when the backfill finds no group either", async () => {
      const { delivered, deliver } = deliverer({});
      const backfill = vi.fn().mockResolvedValue(undefined);
      const groups = vi.fn().mockResolvedValue([]);
      const res = await routeSharedWebhook({
        account: "T1",
        groups,
        backfill,
        deliver,
      });
      expect(res.status).toBe(200);
      expect(backfill).toHaveBeenCalledTimes(1);
      expect(groups).toHaveBeenCalledTimes(2);
      expect(delivered).toEqual([]);
    });

    it("treats a failing backfill as no groups, still answering 200", async () => {
      const { deliver } = deliverer({});
      const backfill = vi.fn().mockRejectedValue(new Error("pear down"));
      const res = await routeSharedWebhook({
        account: "T1",
        groups: async () => [],
        backfill,
        deliver,
      });
      expect(res.status).toBe(200);
    });
  });
});

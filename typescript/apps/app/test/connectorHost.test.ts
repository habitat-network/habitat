import type { DidString } from "@atproto/syntax";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  BACKFILL_COOLDOWN_MS,
  BACKFILL_MAX_GROUPS,
} from "@habitat-network/connector-sdk";
import { poll, syncNow } from "@habitat-network/connector-gong";
import {
  crawlStart as salesforceStart,
  poll as salesforcePoll,
} from "@habitat-network/connector-salesforce";
import { gong } from "@/server/connectors/gong";
import { salesforce } from "@/server/connectors/salesforce";
import {
  hostConnector,
  HOSTED,
  runCron,
  type HostDef,
  type Work,
} from "@/server/connectors/host";

// A fake connector over in-memory group objects, registry and queues.

type Body = { step: string };

const ORG = "did:plc:org" as DidString;
const OTHER = "did:plc:other" as DidString;
const env = {} as Env;

let calls: string[];
let groups: Map<string, FakeGroup>;
let registered: Set<string>;
let accounts: Map<string, string | null>;
let tried: Map<string, number>;
let now: number;
let sent: { lane: string; group: string; body: Body }[];

class FakeGroup {
  settings = new Map<string, unknown>();
  account: () => Promise<string | null> = async () => null;
  verify: (raw: string) => Promise<boolean> = async () => true;
  constructor(readonly did: string) {}
  async getSetting(k: string) {
    return this.settings.get(k);
  }
  async setSetting(k: string, v: unknown) {
    calls.push(`setSetting ${k} ${JSON.stringify(v)}`);
    this.settings.set(k, v);
  }
  async sharedWebhookAccount() {
    calls.push(`refresh ${this.did}`);
    return this.account();
  }
  async verifyWebhook(raw: string) {
    calls.push(`verify ${this.did}`);
    return this.verify(raw);
  }
}

const groupOf = (did: string) => {
  let g = groups.get(did);
  if (!g) groups.set(did, (g = new FakeGroup(did)));
  return g;
};

const registry = {
  async addGroup(did: string) {
    calls.push("addGroup");
    registered.add(did);
  },
  async removeGroup(did: string) {
    registered.delete(did);
  },
  async hasGroup(did: string) {
    return registered.has(did);
  },
  async listGroups() {
    return [...registered].sort();
  },
  async setWebhookAccount(did: string, account: string | null) {
    accounts.set(did, account);
  },
  async groupsForWebhookAccount(account: string) {
    return [...accounts].filter(([, a]) => a === account).map(([d]) => d);
  },
  // As the SDK's WebhookAccounts.claimBackfill, on the test's clock.
  async claimWebhookBackfill() {
    const due = [...registered]
      .sort()
      .filter((d) => !accounts.has(d))
      .filter((d) => (tried.get(d) ?? -Infinity) <= now - BACKFILL_COOLDOWN_MS)
      .slice(0, BACKFILL_MAX_GROUPS);
    for (const d of due) tried.set(d, now);
    return due;
  },
};

const namespace = <T>(get: (name: string) => T) =>
  ({ idFromName: (name: string) => name, get }) as never;

const queue = (lane: string) => ({
  sendBatch: async (msgs: { body: { group: string; body: Body } }[]) => {
    for (const m of msgs) {
      calls.push(`enqueue ${lane} ${m.body.body.step}`);
      sent.push({ lane, group: m.body.group, body: m.body.body });
    }
  },
});

const crawl: Work<Body>[] = [{ lane: "access", body: { step: "crawl" } }];

const def = (over: Partial<HostDef<Body>> = {}): HostDef<Body> => ({
  id: "slack",
  connector: () => ({
    handleAccess: async () => {},
    handleContent: async () => {},
  }),
  group: () => namespace(groupOf),
  registry: () => namespace(() => registry),
  queues: () =>
    ({ access: queue("access"), content: queue("content") }) as never,
  queueNames: ["connector-slack-access", "connector-slack-content"],
  crawlStart: () => crawl,
  webhook: {
    sharedPath: "/connectors/slack/webhook",
    unverified: (_req, payload) => {
      const p = payload as { challenge?: string } | undefined;
      return p?.challenge
        ? Response.json({ challenge: p.challenge })
        : undefined;
    },
    accountOf: (payload) => (payload as { team?: string }).team,
    toWork: (req, _payload) => [
      { lane: "content", body: { step: req.headers.get("x-kind") ?? "event" } },
    ],
  },
  ...over,
});

let errors: ReturnType<typeof vi.spyOn>;
beforeEach(() => {
  calls = [];
  groups = new Map();
  registered = new Set();
  accounts = new Map();
  tried = new Map();
  now = 1_000_000;
  sent = [];
  errors = vi.spyOn(console, "error").mockImplementation(() => {});
});
afterEach(() => errors.mockRestore());

const post = (
  path: string,
  body: string,
  headers: Record<string, string> = {},
) =>
  new Request(`https://app.example${path}`, { method: "POST", body, headers });

describe("handleQueue", () => {
  it("is false for another connector's queue", async () => {
    const batch = { queue: "connector-github-content", messages: [] } as never;
    expect(await hostConnector(def()).handleQueue(batch, env)).toBe(false);
  });

  it("runs a batch from its own queues", async () => {
    const batch = { queue: "connector-slack-access", messages: [] } as never;
    expect(await hostConnector(def()).handleQueue(batch, env)).toBe(true);
  });
});

describe("start", () => {
  it("sets the source, adds the group, refreshes its route, then crawls", async () => {
    groupOf(ORG).account = async () => "T1";
    await hostConnector(def()).start(env, ORG, "conn1");
    expect(calls).toEqual([
      'setSetting source {"connection":"conn1"}',
      "addGroup",
      `refresh ${ORG}`,
      "enqueue access crawl",
    ]);
    expect(accounts.get(ORG)).toBe("T1");
  });

  it("still crawls when refreshing the webhook account rejects", async () => {
    groupOf(ORG).account = async () => {
      throw new Error("pear down");
    };
    await hostConnector(def()).start(env, ORG, "conn1");
    expect(calls.at(-1)).toBe("enqueue access crawl");
    expect(errors).toHaveBeenCalledWith(
      "slack: refreshing the webhook account failed",
      { org: ORG, error: "pear down" },
    );
  });

  it("waits for the refresh before enqueuing the crawl", async () => {
    let release!: (a: string | null) => void;
    groupOf(ORG).account = () => new Promise((r) => (release = r));
    const started = hostConnector(def()).start(env, ORG, "conn1");
    await vi.waitFor(() => expect(calls).toContain(`refresh ${ORG}`));
    expect(calls.some((c) => c.startsWith("enqueue"))).toBe(false);
    release(null);
    await started;
    expect(calls.at(-1)).toBe("enqueue access crawl");
    expect(errors).not.toHaveBeenCalled();
  });

  it("sets no source for a connector reading with members' connections", async () => {
    await hostConnector(def()).start(env, ORG, undefined);
    expect(calls.some((c) => c.startsWith("setSetting"))).toBe(false);
    expect(calls.at(-1)).toBe("enqueue access crawl");
  });

  it("enqueues the connector's own work for a start in place of its crawl", async () => {
    const hosted = hostConnector(
      def({ onStart: () => [{ lane: "content", body: { step: "now" } }] }),
    );
    await hosted.start(env, ORG, "conn1");
    expect(calls.at(-1)).toBe("enqueue content now");
    expect(sent).toHaveLength(1);
    await hosted.crawlGroups(env);
    expect(calls.at(-1)).toBe("enqueue access crawl");
  });

  it("refreshes no route without a shared app", async () => {
    const hosted = hostConnector(def({ webhook: undefined }));
    await hosted.start(env, ORG, "conn1");
    expect(calls).toEqual([
      'setSetting source {"connection":"conn1"}',
      "addGroup",
      "enqueue access crawl",
    ]);
  });

  it.each([false, true])(
    "leaves the group running or not, as it was, when it fails (was: %s)",
    async (was) => {
      if (was) registered.add(ORG);
      const hosted = hostConnector(
        def({
          crawlStart: () => {
            throw new Error("the queue is down");
          },
        }),
      );
      await expect(hosted.start(env, ORG, "conn1")).rejects.toThrow(
        "the queue is down",
      );
      expect(await hosted.running(env, ORG)).toBe(was);
    },
  );

  it("reads back the connection it started with", async () => {
    const hosted = hostConnector(def());
    expect(await hosted.connection(env, ORG)).toBeUndefined();
    expect(await hosted.running(env, ORG)).toBe(false);
    await hosted.start(env, ORG, "conn1");
    expect(await hosted.connection(env, ORG)).toBe("conn1");
    expect(await hosted.running(env, ORG)).toBe(true);
  });
});

describe("handleWebhook", () => {
  const hosted = () => hostConnector(def());
  const group = `/connectors/slack/webhook/${ORG}`;

  it("is 405 for a GET", async () => {
    const res = await hosted().handleWebhook(
      new Request(`https://app.example${group}`),
      env,
    );
    expect(res.status).toBe(405);
  });

  it("is 404 for an unknown path or an unregistered group", async () => {
    expect(
      (await hosted().handleWebhook(post("/connectors/slack/hook", "{}"), env))
        .status,
    ).toBe(404);
    expect((await hosted().handleWebhook(post(group, "{}"), env)).status).toBe(
      404,
    );
    expect(calls).toEqual([]);
  });

  it("is 400 for a body that isn't JSON", async () => {
    registered.add(ORG);
    const res = await hosted().handleWebhook(post(group, "nope"), env);
    expect(res.status).toBe(400);
    expect(calls).toEqual([]);
  });

  it("returns the unverified answer as is", async () => {
    const res = await hosted().handleWebhook(
      post(group, '{"challenge":"c1"}'),
      env,
    );
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ challenge: "c1" });
    expect(calls).toEqual([]);
  });

  it("verifies a group's webhook and enqueues its work", async () => {
    registered.add(ORG);
    const res = await hosted().handleWebhook(
      post(group, "{}", { "x-kind": "message" }),
      env,
    );
    expect(res.status).toBe(200);
    expect(calls).toEqual([`verify ${ORG}`, "enqueue content message"]);
    expect(sent[0]!.group).toBe(ORG);
  });

  it("is 401 for a bad signature", async () => {
    registered.add(ORG);
    groupOf(ORG).verify = async () => false;
    const res = await hosted().handleWebhook(post(group, "{}"), env);
    expect(res.status).toBe(401);
    expect(sent).toEqual([]);
  });

  it("is 503 when verification throws", async () => {
    registered.add(ORG);
    groupOf(ORG).verify = async () => {
      throw new Error("pear down");
    };
    const res = await hosted().handleWebhook(post(group, "{}"), env);
    expect(res.status).toBe(503);
    expect(errors).toHaveBeenCalledWith("slack webhook: verification failed", {
      org: ORG,
      error: "pear down",
    });
  });

  it("routes the shared app's webhook to the account's groups", async () => {
    registered.add(ORG).add(OTHER);
    accounts.set(ORG, "T1").set(OTHER, "T2");
    const res = await hosted().handleWebhook(
      post("/connectors/slack/webhook", '{"team":"T1"}'),
      env,
    );
    expect(res.status).toBe(200);
    expect(calls).toEqual([`verify ${ORG}`, "enqueue content event"]);
  });

  it("backfills routes of groups never asked, concurrently, logging failures", async () => {
    registered.add(ORG).add(OTHER);
    const pending: (() => void)[] = [];
    groupOf(ORG).account = () =>
      new Promise((r) => pending.push(() => r("T1")));
    groupOf(OTHER).account = () =>
      new Promise((_, reject) =>
        pending.push(() => reject(new Error("pear down"))),
      );
    const answered = hosted().handleWebhook(
      post("/connectors/slack/webhook", '{"team":"T1"}'),
      env,
    );
    // Both are asked before either answers.
    await vi.waitFor(() => expect(pending).toHaveLength(2));
    for (const answer of pending) answer();
    const res = await answered;
    expect(res.status).toBe(200);
    expect(accounts.get(ORG)).toBe("T1");
    expect(errors).toHaveBeenCalledWith(
      "slack: refreshing the webhook account failed",
      { org: OTHER, error: "pear down" },
    );
    expect(calls.slice(-2)).toEqual([`verify ${ORG}`, "enqueue content event"]);
  });

  it("does not ask a group whose route can't be read again until the cooldown is over", async () => {
    registered.add(ORG).add(OTHER);
    groupOf(ORG).account = async () => {
      throw new Error("pear down");
    };
    groupOf(OTHER).account = async () => "T2";
    const unknown = () =>
      hosted().handleWebhook(
        post("/connectors/slack/webhook", '{"team":"T9"}'),
        env,
      );
    expect((await unknown()).status).toBe(200);
    expect(calls).toEqual([`refresh ${ORG}`, `refresh ${OTHER}`]);

    // Anyone can send these: the failing group is left alone meanwhile.
    calls = [];
    now += BACKFILL_COOLDOWN_MS - 1;
    expect((await unknown()).status).toBe(200);
    expect((await unknown()).status).toBe(200);
    expect(calls).toEqual([]);

    now += 1;
    expect((await unknown()).status).toBe(200);
    expect(calls).toEqual([`refresh ${ORG}`]);

    // The long cron asks whatever the backfill did.
    calls = [];
    await hosted().crawlGroups(env);
    expect(calls.filter((c) => c.startsWith("refresh"))).toEqual([
      `refresh ${ORG}`,
      `refresh ${OTHER}`,
    ]);
  });

  it("asks at most BACKFILL_MAX_GROUPS groups for one webhook", async () => {
    for (let i = 0; i < BACKFILL_MAX_GROUPS + 5; i++) {
      registered.add(`did:plc:g${String(i).padStart(3, "0")}`);
    }
    const res = await hosted().handleWebhook(
      post("/connectors/slack/webhook", '{"team":"T9"}'),
      env,
    );
    expect(res.status).toBe(200);
    expect(calls.filter((c) => c.startsWith("refresh"))).toHaveLength(
      BACKFILL_MAX_GROUPS,
    );
  });

  it("is 404 on the shared path without a shared app", async () => {
    const res = await hostConnector(
      def({ webhook: { toWork: () => [] } }),
    ).handleWebhook(post("/connectors/slack/webhook", "{}"), env);
    expect(res.status).toBe(404);
  });

  describe("parsing after verification", () => {
    const late = () =>
      hostConnector(
        def({
          webhook: {
            toWork: () => [],
            parseAfterVerify: true,
            acceptedStatus: 204,
          },
        }),
      );

    it("is 401 for a bad signature whatever the body", async () => {
      registered.add(ORG);
      groupOf(ORG).verify = async () => false;
      expect(
        (await late().handleWebhook(post(group, "nope"), env)).status,
      ).toBe(401);
    });

    it("is 400 for a verified body that isn't JSON", async () => {
      registered.add(ORG);
      expect(
        (await late().handleWebhook(post(group, "nope"), env)).status,
      ).toBe(400);
      expect(calls).toEqual([`verify ${ORG}`]);
    });

    it("answers an accepted webhook with its status", async () => {
      registered.add(ORG);
      expect((await late().handleWebhook(post(group, "{}"), env)).status).toBe(
        204,
      );
    });
  });
});

describe("isWebhook", () => {
  it("is the shared path and each group's", () => {
    const hosted = hostConnector(def());
    const is = (p: string) =>
      hosted.isWebhook(new URL(`https://a.example${p}`));
    expect(is("/connectors/slack/webhook")).toBe(true);
    expect(is(`/connectors/slack/webhook/${ORG}`)).toBe(true);
    expect(is(`/connectors/github/webhook/${ORG}`)).toBe(false);
    expect(is("/connectors/slack/webhook/x")).toBe(false);
  });

  it("is never for a connector without webhooks", () => {
    const hosted = hostConnector(def({ webhook: undefined }));
    expect(
      hosted.isWebhook(
        new URL(`https://a.example/connectors/slack/webhook/${ORG}`),
      ),
    ).toBe(false);
  });
});

describe("crons", () => {
  it("crawlGroups refreshes each group's route, logging failures, and crawls it", async () => {
    registered.add(ORG).add(OTHER);
    groupOf(ORG).account = async () => {
      throw new Error("pear down");
    };
    groupOf(OTHER).account = async () => "T2";
    await hostConnector(def()).crawlGroups(env);
    expect(calls).toEqual([
      `refresh ${ORG}`,
      "enqueue access crawl",
      `refresh ${OTHER}`,
      "enqueue access crawl",
    ]);
    expect(accounts.get(OTHER)).toBe("T2");
    expect(errors).toHaveBeenCalledWith(
      "slack: refreshing the webhook account failed",
      { org: ORG, error: "pear down" },
    );
  });

  it("crawlGroups does nothing without a periodic crawl", async () => {
    registered.add(ORG);
    await hostConnector(def({ periodicCrawl: false })).crawlGroups(env);
    expect(calls).toEqual([]);
  });

  it("pollGroups enqueues each group's poll, and nothing without one", async () => {
    registered.add(ORG);
    await hostConnector(def()).pollGroups(env);
    expect(calls).toEqual([]);
    await hostConnector(
      def({ poll: () => [{ lane: "content", body: { step: "poll" } }] }),
    ).pollGroups(env);
    expect(calls).toEqual(["enqueue content poll"]);
  });

  // Two connectors of which the first can queue nothing for ORG.
  const broken = () => {
    registered.add(ORG).add(OTHER);
    const sendBatch = async (msgs: { body: { group: string } }[]) => {
      if (msgs[0]!.body.group === ORG) throw new Error("queue down");
      calls.push(`enqueue broken ${msgs[0]!.body.group}`);
    };
    const queues = () =>
      ({ access: { sendBatch }, content: { sendBatch } }) as never;
    const poll = () => [{ lane: "content" as const, body: { step: "poll" } }];
    return [
      hostConnector(def({ id: "gong", queues, poll })),
      hostConnector(def({ poll })),
    ];
  };

  it("goes on to the other groups and connectors when one fails, and then fails", async () => {
    await expect(runCron(broken(), env, { crawl: false })).rejects.toThrow(
      "gong: polling failed for 1 of 2 groups",
    );
    expect(calls).toEqual([
      `enqueue broken ${OTHER}`,
      "enqueue content poll",
      "enqueue content poll",
    ]);
    expect(errors).toHaveBeenCalledWith("gong: polling a group failed", {
      org: ORG,
      error: "queue down",
    });
  });

  it("crawls though polling failed, past a group that fails", async () => {
    await expect(runCron(broken(), env, { crawl: true })).rejects.toThrow(
      "gong: crawling failed for 1 of 2 groups",
    );
    expect(calls.filter((c) => c.startsWith("enqueue"))).toEqual([
      `enqueue broken ${OTHER}`,
      "enqueue content poll",
      "enqueue content poll",
      `enqueue broken ${OTHER}`,
      "enqueue access crawl",
      "enqueue access crawl",
    ]);
  });

  it("goes on past a connector whose groups can't be listed", async () => {
    registered.add(ORG);
    const poll = () => [{ lane: "content" as const, body: { step: "poll" } }];
    const down = () =>
      namespace(() => ({
        listGroups: async () => {
          throw new Error("registry down");
        },
      }));
    const hosted = [
      hostConnector(def({ poll, registry: down })),
      hostConnector(def({ poll })),
    ];
    await expect(runCron(hosted, env, { crawl: false })).rejects.toThrow(
      "registry down",
    );
    expect(calls).toEqual(["enqueue content poll"]);
  });

  it("fails for nothing when all is well", async () => {
    registered.add(ORG);
    await runCron([hostConnector(def())], env, { crawl: true });
    expect(calls).toContain("enqueue access crawl");
  });
});

describe("Gong", () => {
  const gongEnv = {
    GONG_CONNECTOR: namespace(groupOf),
    GONG_CONNECTOR_REGISTRY: namespace(() => registry),
    GONG_CONNECTOR_ACCESS: queue("access"),
    GONG_CONNECTOR_CONTENT: queue("content"),
  } as unknown as Env;
  const work = () => sent.map(({ lane, body }) => ({ lane, body }) as unknown);

  it("is polled on the short cron", async () => {
    registered.add(ORG);
    await gong.pollGroups(gongEnv);
    expect(work()).toEqual(poll());
  });

  it("syncs at once when an admin connects it, or connects it again", async () => {
    await gong.start(gongEnv, ORG, "conn1");
    // One tick, that also runs what failed while the connection didn't work.
    expect(work()).toEqual(
      expect.arrayContaining([
        ...syncNow(),
        { lane: "access", body: { t: "identities.match" } },
        { lane: "access", body: { t: "identities.access" } },
      ]),
    );
    expect(sent).toHaveLength(3);
  });

  it("takes work from its own two queues", async () => {
    for (const lane of ["access", "content"]) {
      const batch = { queue: `connector-gong-${lane}`, messages: [] } as never;
      expect(await gong.handleQueue(batch, gongEnv)).toBe(true);
    }
  });

  it("is among the connectors the entry serves", async () => {
    expect(await HOSTED.gong()).toBe(gong);
  });
});

describe("Salesforce", () => {
  const salesforceEnv = {
    SALESFORCE_CONNECTOR: namespace(groupOf),
    SALESFORCE_CONNECTOR_REGISTRY: namespace(() => registry),
    SALESFORCE_CONNECTOR_ACCESS: queue("access"),
    SALESFORCE_CONNECTOR_CONTENT: queue("content"),
  } as unknown as Env;
  const work = () => sent.map(({ lane, body }) => ({ lane, body }) as unknown);

  it("is polled on the short cron", async () => {
    registered.add(ORG);
    await runCron([salesforce], salesforceEnv, { crawl: false });
    expect(work()).toEqual(salesforcePoll());
  });

  it("gets one tick from the long cron too, and the links of users", async () => {
    registered.add(ORG);
    await runCron([salesforce], salesforceEnv, { crawl: true });
    expect(work()).toEqual([
      ...salesforcePoll(),
      { lane: "access", body: { t: "identities.match" } },
      { lane: "access", body: { t: "identities.access" } },
    ]);
  });

  it("starts with no connection of its own", async () => {
    await salesforce.start(salesforceEnv, ORG, undefined);
    expect(calls.some((c) => c.startsWith("setSetting"))).toBe(false);
    expect(work()).toHaveLength(3);
    expect(work()).toEqual(expect.arrayContaining(salesforceStart()));
  });

  it("takes work from its own two queues", async () => {
    for (const lane of ["access", "content"]) {
      const batch = {
        queue: `connector-salesforce-${lane}`,
        messages: [],
      } as never;
      expect(await salesforce.handleQueue(batch, salesforceEnv)).toBe(true);
    }
  });

  it("is among the connectors the entry serves", async () => {
    expect(await HOSTED.salesforce()).toBe(salesforce);
  });
});

import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { runnerFor } from "@/server/connectors/setup";

const calls: string[] = [];
const refresh = vi.fn();

const fakes = (name: "slack" | "github") => {
  const Name = name === "slack" ? "Slack" : "GitHub";
  const Enq = name === "slack" ? "Slack" : "GitHub";
  return {
    [`${name}Group`]: () => ({
      setSetting: async (k: string, v: unknown) => {
        calls.push(`setSetting ${k} ${JSON.stringify(v)}`);
      },
    }),
    [`${name}Registry`]: () => ({
      addGroup: async () => {
        calls.push("addGroup");
      },
    }),
    [`refresh${Name}WebhookAccount`]: async () => {
      calls.push("refresh");
      await refresh();
    },
    [`enqueue${Enq}`]: async (_env: unknown, _org: unknown, work: unknown) => {
      calls.push(`enqueue ${JSON.stringify(work)}`);
    },
    [`${name}CrawlStart`]: () => ({ crawl: name }),
  };
};

vi.mock("@/server/connectors/slack", () => fakes("slack"));
vi.mock("@/server/connectors/github", () => fakes("github"));

const org = "did:plc:org" as never;
const env = {} as Env;

describe.each([["slack"], ["github"]] as const)("%s runner start", (id) => {
  let errors: ReturnType<typeof vi.spyOn>;
  beforeEach(() => {
    calls.length = 0;
    refresh.mockReset();
    errors = vi.spyOn(console, "error").mockImplementation(() => {});
  });
  afterEach(() => errors.mockRestore());

  const start = async () => {
    const runner = await Effect.runPromise(runnerFor(env, id));
    await runner.start(org, "conn1");
  };

  it("starts when refreshing the webhook account fails", async () => {
    refresh.mockRejectedValue(new Error("pear down"));
    await start();
    expect(calls).toEqual([
      'setSetting source {"connection":"conn1"}',
      "addGroup",
      "refresh",
      `enqueue {"crawl":"${id}"}`,
    ]);
    expect(errors).toHaveBeenCalledWith(
      `${id}: refreshing the webhook account failed`,
      { org, error: "pear down" },
    );
  });

  it("waits for the refresh before enqueuing the crawl", async () => {
    let release!: () => void;
    refresh.mockReturnValue(new Promise<void>((r) => (release = r)));
    const started = start();
    await vi.waitFor(() => expect(calls).toContain("refresh"));
    expect(calls.some((c) => c.startsWith("enqueue"))).toBe(false);
    release();
    await started;
    expect(calls.at(-1)).toBe(`enqueue {"crawl":"${id}"}`);
    expect(errors).not.toHaveBeenCalled();
  });
});

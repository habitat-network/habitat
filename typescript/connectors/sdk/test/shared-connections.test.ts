import { describe, expect, it, vi } from "vitest";
import type { GroupContext } from "../src/context.ts";
import { ConnectionUnavailable } from "../src/credentials.ts";
import { PearError, type Did, type FetchHandler } from "../src/pear.ts";
import { SharedConnectionsGroup, sharedWorkerSources } from "../src/worker.ts";

vi.mock("cloudflare:workers", () => ({
  DurableObject: class {
    constructor(
      protected ctx: unknown,
      protected env: unknown,
    ) {}
  },
}));

const GROUP = "did:web:org.example" as Did;

class Group extends SharedConnectionsGroup<FetchHandler> {
  protected pearFetch(): FetchHandler {
    return this.env;
  }
}

/** The group's sources, over a namespace that keeps of an error only its message, as RPC does. */
function sourcesOver(pear: FetchHandler, provider = "example.com") {
  const ctx = { id: { name: GROUP }, storage: { sql: { exec: () => ({ toArray: () => [] }) } } };
  const group = new Group(ctx as unknown as DurableObjectState, pear);
  const stub = new Proxy(group, {
    get: (target, name) => {
      const method = Reflect.get(target, name) as (...args: unknown[]) => Promise<unknown>;
      return async (...args: unknown[]) => {
        try {
          return structuredClone(await method.apply(target, structuredClone(args)));
        } catch (err) {
          throw new Error((err as Error).message);
        }
      };
    },
  });
  const groups = { idFromName: (name: string) => name, get: () => stub };
  return sharedWorkerSources(
    groups as unknown as DurableObjectNamespace<Group>,
    provider,
  )({ group: GROUP } as GroupContext);
}

const answer = (status: number, body: unknown): FetchHandler => async () =>
  new Response(JSON.stringify(body), { status });

const caught = (p: Promise<unknown>) =>
  p.then(
    () => undefined,
    (err: unknown) => err,
  );

describe("shared connections", () => {
  it("answers with the source's response", async () => {
    const sources = sourcesOver(
      answer(200, { status: 201, headers: [{ name: "x-a", value: "1" }], body: "hi" }),
    );
    const res = await sources.fetch("c1")("/thing");
    expect([res.status, res.headers.get("x-a"), await res.text()]).toEqual([201, "1", "hi"]);
  });

  it("tells an unusable connection from pear's own refusals across RPC", async () => {
    const unusable = sourcesOver(
      answer(400, { error: "ConnectionUnavailable", message: "reconnect it" }),
    );
    const err = await caught(unusable.fetch("c1")("/thing"));
    expect(err).toBeInstanceOf(ConnectionUnavailable);
    expect((err as Error).message).toBe("reconnect it");

    const refused = sourcesOver(answer(403, { error: "NotAuthorized", message: "lost the role" }));
    for (const call of [() => refused.fetch("c1")("/thing"), () => refused.connections()]) {
      const err = await caught(call());
      expect(err).toBeInstanceOf(PearError);
      expect(err).toMatchObject({
        status: 403,
        error: "NotAuthorized",
        message: "NotAuthorized: lost the role",
      });
    }
  });

  it("asks pear for the named provider only", async () => {
    const paths: string[] = [];
    const sources = sourcesOver(async (path) => {
      paths.push(path);
      return new Response(
        JSON.stringify({ connections: [{ id: "c1", provider: "a b.com", member: "did:plc:m" }] }),
      );
    }, "a b.com");
    expect(await sources.connections()).toEqual([
      { id: "c1", provider: "a b.com", member: "did:plc:m" },
    ]);
    expect(paths).toEqual(["/xrpc/network.habitat.credential.listUsable?provider=a%20b.com"]);
  });

  it("lets any other failure be retried", async () => {
    const sources = sourcesOver(async () => {
      throw new Error("network down");
    });
    for (const call of [() => sources.fetch("c1")("/thing"), () => sources.connections()]) {
      const err = await caught(call());
      expect(err).not.toBeInstanceOf(ConnectionUnavailable);
      expect(err).not.toBeInstanceOf(PearError);
      expect((err as Error).message).toBe("network down");
    }
  });
});

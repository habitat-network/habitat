import type { DidString } from "@atproto/syntax";
import { env as testEnv } from "cloudflare:workers";
import { Effect, Layer } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import { getDb } from "@/db";
import { oauthSessions } from "@/db/schema";
import type { Hosted } from "@/server/connectors/host";
import { connectorView, linkIdentities } from "@/server/fns/connectorShared";
import { AppEnv } from "@/server/effect/services";
import { storeConnectorSession } from "./connectorSession";

const ORG = "did:web:org.example" as DidString;
const env = { ...testEnv, APP_BASE_URL: "https://app.example" } as Env;

interface Fake {
  // What the connector reads with, when it is set.
  source?: { connection: string };
  connected: boolean;
  account: string | null | Error;
  identities: Record<string, string>;
  enqueued: unknown[];
}

// fakeHosted is the part of a hosted connector the shared bodies use.
function fakeHosted(fake: Fake): Hosted<unknown> {
  const group = {
    sharedWebhookAccount: async () => {
      if (fake.account instanceof Error) throw fake.account;
      return fake.account;
    },
    identities: async () => fake.identities,
  };
  return {
    id: "slack",
    groupOf: () => group,
    registryOf: () => ({ hasGroup: async () => fake.connected }),
    running: async () => fake.connected,
    connection: async () => fake.source?.connection,
    enqueue: async (_env: Env, _org: DidString, work: unknown[]) => {
      fake.enqueued.push(...work);
    },
  } as unknown as Hosted<unknown>;
}

const run = <A, E>(effect: Effect.Effect<A, E, AppEnv>) =>
  Effect.runPromise(effect.pipe(Effect.provide(Layer.succeed(AppEnv, env))));

const listed = [{ id: "U1", name: "Ann", email: "ann@example.com" }];
const options = (webhook: boolean) => ({
  available: true,
  webhook,
  usersWhat: "the workspace's users",
  listUsers: async () => listed,
});

describe("connectorView", () => {
  beforeEach(() => storeConnectorSession("slack", ORG));

  const fake = (over: Partial<Fake> = {}): Fake => ({
    connected: true,
    source: { connection: "conn-1" },
    account: null,
    identities: { U1: "did:plc:ann" },
    enqueued: [],
    ...over,
  });

  it("is a shared app when the group's shared webhook account is set", async () => {
    const view = await run(
      connectorView(fakeHosted(fake({ account: "T123" })), ORG, options(true)),
    );
    expect(view.sharedApp).toBe(true);
  });

  it("gives the per-group webhook path when the group has its own app", async () => {
    const view = await run(
      connectorView(fakeHosted(fake()), ORG, options(true)),
    );
    expect(view.sharedApp).toBe(false);
    expect(view.webhookUrl).toBe(
      `https://app.example/connectors/slack/webhook/${ORG}`,
    );
    expect(view.connection).toBe("conn-1");
    expect(view.users).toEqual(listed);
    expect(view.identities).toEqual({ U1: "did:plc:ann" });
  });

  it("is not connected without a connection, though it once started", async () => {
    const view = await run(
      connectorView(
        fakeHosted(fake({ source: undefined })),
        ORG,
        options(false),
      ),
    );
    expect(view.connected).toBe(false);
    expect(view.users).toEqual([]);
  });

  it("is not connected without its session, though it once started", async () => {
    await getDb(testEnv).delete(oauthSessions);
    const view = await run(
      connectorView(fakeHosted(fake()), ORG, options(true)),
    );
    expect(view).toMatchObject({
      connected: false,
      connection: null,
      users: [],
      identities: {},
    });
  });

  it("is not shared when the account can't be read", async () => {
    const view = await run(
      connectorView(
        fakeHosted(fake({ account: new Error("pear down") })),
        ORG,
        options(true),
      ),
    );
    expect(view.sharedApp).toBe(false);
  });

  it("has no users, identities or shared app when not connected", async () => {
    const view = await run(
      connectorView(
        fakeHosted(fake({ connected: false, account: "T123" })),
        ORG,
        options(true),
      ),
    );
    expect(view).toMatchObject({
      connected: false,
      connection: null,
      sharedApp: false,
      users: [],
      usersError: null,
      identities: {},
    });
  });

  it("leaves out the webhook fields for a source with no webhooks", async () => {
    const view = await run(
      connectorView(fakeHosted(fake()), ORG, options(false)),
    );
    expect(view).not.toHaveProperty("webhookUrl");
    expect(view).not.toHaveProperty("sharedApp");
  });

  it("reports a failed user listing without failing the view", async () => {
    const view = await run(
      connectorView(fakeHosted(fake()), ORG, {
        ...options(true),
        listUsers: async () => {
          throw new Error("rate limited");
        },
      }),
    );
    expect(view.users).toEqual([]);
    expect(view.usersError).toBe("listing the workspace's users: rate limited");
  });
});

describe("linkIdentities", () => {
  it("enqueues the identities' work for a running connector", async () => {
    const f: Fake = {
      connected: true,
      account: null,
      identities: {},
      enqueued: [],
    };
    const out = await run(
      linkIdentities(
        fakeHosted(f),
        ORG,
        { U1: "did:plc:ann" as DidString },
        (map) => [{ lane: "access", body: map }],
        "Slack",
      ),
    );
    expect(out).toEqual({ linked: 1 });
    expect(f.enqueued).toEqual([
      { lane: "access", body: { U1: "did:plc:ann" } },
    ]);
  });

  it("refuses when the connector isn't running", async () => {
    const f: Fake = {
      connected: false,
      account: null,
      identities: {},
      enqueued: [],
    };
    const err = await run(
      Effect.flip(linkIdentities(fakeHosted(f), ORG, {}, () => [], "Slack")),
    );
    expect(err.message).toBe(
      "Start the Slack connector before linking its users.",
    );
    expect(f.enqueued).toEqual([]);
  });
});

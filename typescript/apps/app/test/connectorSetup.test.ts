import { env } from "cloudflare:workers";
import type { DidString } from "@atproto/syntax";
import { Effect, Layer } from "effect";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { getDb } from "@/db";
import { oauthSessions, oauthStates } from "@/db/schema";
import {
  ALL_CONNECTORS,
  connectorClientScope,
  connectorSpec,
  type ConnectorId,
} from "@/server/connectors/catalog";
import { HOSTED } from "@/server/connectors/host";
import {
  completeSetup,
  connectorStates,
  startSetup,
} from "@/server/connectors/setup";
import { AppEnv, CurrentSession, Database } from "@/server/effect/services";
import type { GroupAccess } from "@/server/group/access";
import { endConnectors } from "@/server/group/connection";
import { connectorSessions } from "@/server/oauth";
import { storeConnectorSession } from "./connectorSession";
import { ADMIN_ROLE, fakeGroupAccess, MEMBER_ROLE } from "./fakeGroup";

// An admin sets up one connector at a time: the real OAuth client, stores and
// group objects against a fake pear, which answers an authorization with the
// session the test says and lists connections by the session that asks.

const PEAR = env.APP_HABITAT_URL;
const ADMIN = "did:plc:adminadminadminadminadmi" as DidString;
const MEMBER = "did:plc:membermembermembermember" as DidString;

// The group of a test: its connectors' objects outlive the test, so each has
// its own.
let org: DidString;
let count = 0;

interface Connection {
  id: string;
  provider: string;
  actions: string[];
  member?: string;
  status?: string;
}
const connection = (id: string, connector: ConnectorId): Connection => {
  const { provider, actions } = connectorSpec(connector);
  return { id, provider, actions: [...actions] };
};

// What pear was asked in each pushed authorization request, by its state.
let asked: Map<string, URLSearchParams>;
// The session pear gives for a code: its access token is the code's name.
let grants: Map<string, { scope: string; sub: string }>;
// The connections each access token may use.
let usable: Map<string, Connection[]>;
// Whether pear answers listUsable.
let listing: boolean;
// Whether work can be queued.
let queueing: boolean;
// The work queued for each connector.
let queued: { queue: string; group: string }[];

const server = setupServer(
  http.get(`${PEAR}/.well-known/oauth-protected-resource`, () =>
    HttpResponse.json({ resource: PEAR, authorization_servers: [PEAR] }),
  ),
  http.get(`${PEAR}/.well-known/oauth-authorization-server`, () =>
    HttpResponse.json({
      issuer: PEAR,
      authorization_endpoint: `${PEAR}/oauth/authorize`,
      token_endpoint: `${PEAR}/oauth/token`,
      pushed_authorization_request_endpoint: `${PEAR}/oauth/par`,
      require_pushed_authorization_requests: true,
      response_types_supported: ["code"],
      grant_types_supported: ["authorization_code", "refresh_token"],
      code_challenge_methods_supported: ["S256"],
      token_endpoint_auth_methods_supported: ["none"],
      dpop_signing_alg_values_supported: ["ES256"],
      scopes_supported: ["atproto"],
      authorization_response_iss_parameter_supported: true,
      client_id_metadata_document_supported: true,
    }),
  ),
  http.get(
    `${PEAR}/xrpc/com.atproto.identity.resolveIdentity`,
    ({ request }) => {
      const did = new URL(request.url).searchParams.get("identifier")!;
      return HttpResponse.json({
        did,
        handle: "group.test",
        didDoc: {
          id: did,
          alsoKnownAs: ["at://group.test"],
          service: [
            {
              id: "#atproto_pds",
              type: "AtprotoPersonalDataServer",
              serviceEndpoint: PEAR,
            },
          ],
        },
      });
    },
  ),
  http.post(`${PEAR}/oauth/par`, async ({ request }) => {
    const form = new URLSearchParams(await request.text());
    asked.set(form.get("state")!, form);
    return HttpResponse.json(
      { request_uri: `urn:par:${form.get("state")}`, expires_in: 60 },
      { status: 201 },
    );
  }),
  http.post(`${PEAR}/oauth/token`, async ({ request }) => {
    const form = new URLSearchParams(await request.text());
    const code = form.get("code")!;
    const grant = grants.get(code);
    if (!grant) {
      return HttpResponse.json({ error: "invalid_grant" }, { status: 400 });
    }
    return HttpResponse.json({
      access_token: code,
      refresh_token: `refresh-${code}`,
      token_type: "DPoP",
      expires_in: 3600,
      ...grant,
    });
  }),
  http.get(
    `${PEAR}/xrpc/network.habitat.credential.listUsable`,
    ({ request }) => {
      if (!listing) {
        return HttpResponse.json({ error: "Internal" }, { status: 500 });
      }
      const token = request.headers.get("authorization")!.split(" ")[1]!;
      return HttpResponse.json({ connections: usable.get(token) ?? [] });
    },
  ),
);

beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterAll(() => server.close());

beforeEach(async () => {
  org = `did:web:group${count++}.test`;
  asked = new Map();
  grants = new Map();
  usable = new Map();
  listing = true;
  queueing = true;
  queued = [];
  const db = getDb(env);
  await db.delete(oauthSessions);
  await db.delete(oauthStates);
});

// appEnv is the Worker's own, with these connectors enabled and queues that
// only record what is sent.
function appEnv(connectors = "slack,gong,notion,salesforce"): Env {
  const queues = Object.fromEntries(
    Object.keys(env)
      .filter((name) => /_CONNECTOR_(ACCESS|CONTENT)$/.test(name))
      .map((queue) => [
        queue,
        {
          sendBatch: async (messages: { body: { group: string } }[]) => {
            if (!queueing) throw new Error("the queue is down");
            for (const { body } of messages) {
              queued.push({ queue, group: body.group });
            }
          },
        },
      ]),
  );
  return { ...env, ...queues, APP_CONNECTORS: connectors } as unknown as Env;
}

interface As {
  did?: DidString;
  // The admin's roles, now.
  roles?: string[];
  connectors?: string;
}

// run runs an effect for the signed-in member.
function run<A, E>(
  effect: Effect.Effect<A, E, AppEnv | CurrentSession | GroupAccess | Database>,
  { did = ADMIN, roles = ["admin"], connectors }: As = {},
) {
  const layer = Layer.mergeAll(
    Layer.succeed(AppEnv, appEnv(connectors)),
    Layer.succeed(Database, getDb(env)),
    Layer.succeed(CurrentSession, {
      data: { did },
      update: () => Effect.void,
      clear: Effect.void,
    } as unknown as CurrentSession["Service"]),
    fakeGroupAccess({
      roles: [ADMIN_ROLE, MEMBER_ROLE],
      memberships: [
        { rkey: ADMIN, value: { roles } },
        { rkey: MEMBER, value: { roles: ["member"] } },
      ],
    }),
  );
  return Effect.runPromise(effect.pipe(Effect.provide(layer)));
}

// failure is what an effect fails with.
const failure = <A, E, R>(effect: Effect.Effect<A, E, R>) =>
  Effect.flip(effect);

// start begins the setup of a connector and returns its pending state.
async function start(id: ConnectorId, as?: As) {
  const { redirectUrl } = await run(startSetup(ADMIN, org, id), as);
  const uri = new URL(redirectUrl).searchParams.get("request_uri")!;
  return { redirectUrl, state: uri.replace("urn:par:", "") };
}

// callback is the request pear's redirect makes, with a new session of scope.
function callback(
  state: string,
  { scope, sub = org, code }: { scope: string; sub?: string; code: string },
) {
  grants.set(code, { scope, sub });
  return { state, code, iss: PEAR };
}

const everything = (id: ConnectorId) => connectorClientScope(connectorSpec(id));
const withoutCredential = (id: ConnectorId) =>
  everything(id)
    .split(" ")
    .filter((s) => !s.startsWith("credential:"))
    .join(" ");
// narrower is a scope whose permission set the admin's roles hold in part.
const narrower = (id: ConnectorId, scope = everything(id)) =>
  scope.replace(
    `include:network.habitat.connector.${id}.auth`,
    `space:network.habitat.connector.${id}.channel?authority=*&action=read`,
  );

// setUp sets up a connector as pear answers it: with scope, and with the
// connections the new session may use.
async function setUp(
  id: ConnectorId,
  code: string,
  {
    connections = [],
    scope = everything(id),
    sub,
    as,
  }: {
    connections?: Connection[];
    scope?: string;
    sub?: string;
    as?: As;
  } = {},
) {
  usable.set(code, connections);
  const { state } = await start(id);
  return run(completeSetup(callback(state, { scope, sub, code })), as);
}

const page = (search: object) => ({
  to: "/g/$org/connectors",
  params: { org },
  search,
});

// stored is the access token of a connector's session for the group.
const stored = async (id: ConnectorId) =>
  (await connectorSessions(env, id).get(org))?.tokenSet.access_token;

const status = async (id: ConnectorId) =>
  (await run(connectorStates(org))).find((c) => c.id === id)?.status;

// started is the connectors that run in the group, with their connections.
async function started() {
  const out: Partial<Record<ConnectorId, string | null>> = {};
  for (const { id } of ALL_CONNECTORS) {
    const hosted = await HOSTED[id]();
    if (await hosted.running(env, org)) {
      out[id] = (await hosted.connection(env, org)) ?? null;
    }
  }
  return out;
}

describe("starting a setup", () => {
  it("is for members who configure connectors", async () => {
    const error = await run(failure(startSetup(MEMBER, org, "slack")), {
      did: MEMBER,
    });
    expect(error._tag).toBe("Forbidden");
    expect(asked.size).toBe(0);
  });

  it.each(["gong", "nope"])(
    "is for connectors the deployment runs, not %s",
    async (id) => {
      const error = await run(failure(startSetup(ADMIN, org, id)), {
        connectors: "slack",
      });
      expect(error._tag).toBe("BadRequest");
      expect(asked.size).toBe(0);
    },
  );

  it("asks for the connector's scope as its own client, and names the member", async () => {
    const { redirectUrl, state } = await start("gong");
    const request = asked.get(state)!;
    const clientId = `${env.APP_BASE_URL}/oauth/connectors/gong/client-metadata.json`;
    expect(request.get("client_id")).toBe(clientId);
    expect(request.get("scope")).toBe(everything("gong"));
    const url = new URL(redirectUrl);
    expect(url.searchParams.get("client_id")).toBe(clientId);
    expect(url.searchParams.get("login_hint")).toBe(ADMIN);
  });
});

describe("coming back from a setup", () => {
  it("starts that connector, and no other, with its connection", async () => {
    const next = await setUp("slack", "new", {
      connections: [connection("g1", "gong"), connection("s1", "slack")],
    });
    expect(next).toEqual(page({}));
    expect(await stored("slack")).toBe("new");
    expect(await started()).toEqual({ slack: "s1" });
    expect(await status("slack")).toBe("running");
    expect(await status("gong")).toBe("notSetUp");
    expect(queued.length).toBeGreaterThan(0);
    for (const { queue, group } of queued) {
      expect(queue).toMatch(/^SLACK_/);
      expect(group).toBe(org);
    }
  });

  // Pear leaves the credential out when the admin authorizes without
  // connecting the source, unless members may share their own accounts of it.
  it("starts nothing without the credential, and keeps no session", async () => {
    const next = await setUp("slack", "narrow", {
      scope: withoutCredential("slack"),
    });
    expect(next).toEqual(page({ connector: "slack", problem: "noConnection" }));
    expect(await stored("slack")).toBeUndefined();
    expect(await started()).toEqual({});
    expect(await status("slack")).toBe("notSetUp");
  });

  it.each([
    ["part of the connector's set", narrower("slack")],
    [
      "part of the set and no credential",
      narrower("slack", withoutCredential("slack")),
    ],
    [
      "one of the credential's actions",
      everything("slack").replace("&action=verify", ""),
    ],
  ])("blames the admin's roles for a grant of %s", async (_, scope) => {
    const next = await setUp("slack", "narrow", {
      scope,
      connections: [connection("s1", "slack")],
    });
    expect(next).toEqual(page({ connector: "slack", problem: "notGranted" }));
    expect(await stored("slack")).toBeUndefined();
    expect(await started()).toEqual({});
  });

  // Consent has no connection to pick for these.
  it("blames the roles when a connector on members' connections gets no credential", async () => {
    const next = await setUp("notion", "narrow", {
      scope: withoutCredential("notion"),
    });
    expect(next).toEqual(page({ connector: "notion", problem: "notGranted" }));
    expect(await stored("notion")).toBeUndefined();
  });

  it("keeps the previous session when the new one is narrower", async () => {
    await setUp("slack", "first", { connections: [connection("s1", "slack")] });
    // Another admin's roles cover the credential, but not all of the set.
    const next = await setUp("slack", "narrow", {
      scope: narrower("slack"),
      connections: [connection("s2", "slack")],
    });
    expect(next).toEqual(page({ connector: "slack", problem: "kept" }));
    expect(await stored("slack")).toBe("first");
    expect(await started()).toEqual({ slack: "s1" });
    expect(await status("slack")).toBe("running");
    const hosted = await HOSTED.slack();
    expect(await hosted.usable(env, org)).toMatchObject([{ id: "s1" }]);
  });

  it("leaves a previous session that isn't enough either as it was", async () => {
    await storeConnectorSession("slack", org, {
      scope: withoutCredential("slack"),
      access: "old",
    });
    const next = await setUp("slack", "narrow", {
      scope: narrower("slack"),
    });
    expect(next).toEqual(page({ connector: "slack", problem: "notGranted" }));
    expect(await stored("slack")).toBe("old");
  });

  it("starts nothing when the session may use no connection", async () => {
    const next = await setUp("slack", "new", {
      connections: [
        connection("g1", "gong"),
        // It can't be used for all that the connector does.
        { ...connection("s1", "slack"), actions: ["proxy"] },
        // A member's own is not the group's.
        { ...connection("s2", "slack"), member: MEMBER },
      ],
    });
    expect(next).toEqual(page({ connector: "slack", problem: "noConnection" }));
    expect(await stored("slack")).toBe("new");
    expect(await started()).toEqual({});
    expect(await status("slack")).toBe("noConnection");
    expect(queued).toEqual([]);
  });

  it("clears the connection of a connector that may use none any more", async () => {
    await setUp("slack", "first", { connections: [connection("s1", "slack")] });
    const next = await setUp("slack", "second");
    expect(next).toEqual(page({ connector: "slack", problem: "noConnection" }));
    expect(await stored("slack")).toBe("second");
    const hosted = await HOSTED.slack();
    expect(await hosted.connection(env, org)).toBeUndefined();
    expect(await status("slack")).toBe("noConnection");
  });

  it.each(["notion", "salesforce"] as const)(
    "runs %s without a connection of its own",
    async (id) => {
      expect(await setUp(id, "new")).toEqual(page({}));
      expect(await started()).toEqual({ [id]: null });
      expect(await status(id)).toBe("running");
    },
  );

  it("keeps the connection a connector uses while it still may", async () => {
    const [s1, s2] = [connection("s1", "slack"), connection("s2", "slack")];
    await setUp("slack", "first", { connections: [s2] });
    await setUp("slack", "second", { connections: [s1, s2] });
    expect(await stored("slack")).toBe("second");
    expect(await started()).toEqual({ slack: "s2" });
    await setUp("slack", "third", { connections: [s1] });
    expect(await started()).toEqual({ slack: "s1" });
  });

  // Reconnecting the source makes a new connection; the old one stays listed.
  it("leaves a connection that needs to be reconnected for a working one", async () => {
    const old = connection("s1", "slack");
    await setUp("slack", "first", { connections: [old] });
    const connections = [
      { ...old, status: "needs_reauth" },
      { ...connection("s2", "slack"), status: "active" },
    ];
    expect(await setUp("slack", "second", { connections })).toEqual(page({}));
    expect(await started()).toEqual({ slack: "s2" });
  });

  it("starts nothing on a connection that needs to be reconnected", async () => {
    const next = await setUp("slack", "new", {
      connections: [{ ...connection("s1", "slack"), status: "needs_reauth" }],
    });
    expect(next).toEqual(page({ connector: "slack", problem: "noConnection" }));
    expect(await started()).toEqual({});
    expect(await status("slack")).toBe("noConnection");
  });

  // Its crons would queue work that fails, and its webhooks be answered 503.
  it("takes a connector left without a connection out of its registry until it has one", async () => {
    const connections = [connection("s1", "slack")];
    await setUp("slack", "first", { connections });
    await setUp("slack", "second");
    expect(await started()).toEqual({});
    expect(await status("slack")).toBe("noConnection");
    expect(await setUp("slack", "third", { connections })).toEqual(page({}));
    expect(await started()).toEqual({ slack: "s1" });
    expect(await status("slack")).toBe("running");
  });

  it("runs a connector again after its group was disconnected", async () => {
    const connections = [connection("s1", "slack")];
    await setUp("slack", "first", { connections });
    await run(endConnectors(org));
    expect(await started()).toEqual({});
    expect(await status("slack")).toBe("notSetUp");
    queued = [];
    expect(await setUp("slack", "second", { connections })).toEqual(page({}));
    expect(await started()).toEqual({ slack: "s1" });
    expect(await status("slack")).toBe("running");
    expect(queued.length).toBeGreaterThan(0);
  });

  it("says so when the connections can't be listed, and leaves what runs", async () => {
    await setUp("slack", "first", { connections: [connection("s1", "slack")] });
    listing = false;
    expect(await setUp("slack", "second")).toEqual(
      page({ connector: "slack", problem: "notStarted" }),
    );
    expect(await stored("slack")).toBe("second");
    expect(await started()).toEqual({ slack: "s1" });
    expect(await setUp("gong", "gong")).toEqual(
      page({ connector: "gong", problem: "notStarted" }),
    );
    expect(await stored("gong")).toBe("gong");
    expect(await status("gong")).toBe("noConnection");
  });

  it.each(["slack", "notion"] as const)(
    "says so when %s can't be started, and starts it the next time",
    async (id) => {
      queueing = false;
      const connections = [connection("c1", id)];
      expect(await setUp(id, "first", { connections })).toEqual(
        page({ connector: id, problem: "notStarted" }),
      );
      expect(await stored(id)).toBe("first");
      expect(await status(id)).toBe("notStarted");
      queueing = true;
      expect(await setUp(id, "second", { connections })).toEqual(page({}));
      expect(await status(id)).toBe("running");
    },
  );

  it("stores each session under its own connector, whichever ends first", async () => {
    const slack = await start("slack");
    const gong = await start("gong");
    usable.set("for-slack", [connection("s1", "slack")]);
    usable.set("for-gong", [connection("g1", "gong")]);
    for (const [id, state, code] of [
      ["gong", gong.state, "for-gong"],
      ["slack", slack.state, "for-slack"],
    ] as const) {
      const params = callback(state, { scope: everything(id), code });
      expect(await run(completeSetup(params))).toEqual(page({}));
    }
    expect(await stored("slack")).toBe("for-slack");
    expect(await stored("gong")).toBe("for-gong");
    expect(await started()).toEqual({ slack: "s1", gong: "g1" });
  });
});

describe("a setup that must not be completed", () => {
  beforeEach(async () => {
    await setUp("slack", "first", { connections: [connection("s1", "slack")] });
  });
  // The new session would run with another connection.
  const again = { connections: [connection("s2", "slack")] };
  const expectUnchanged = async () => {
    expect(await getDb(env).select().from(oauthSessions)).toHaveLength(1);
    expect(await stored("slack")).toBe("first");
    expect(await started()).toEqual({ slack: "s1" });
  };

  it("someone else has signed in since", async () => {
    const next = await setUp("slack", "new", { ...again, as: { did: MEMBER } });
    expect(next).toEqual({ to: "/login" });
    await expectUnchanged();
  });

  it("another identity came back than the group", async () => {
    const error = await failureOf(
      setUp("slack", "new", { ...again, sub: "did:web:elsewhere.test" }),
    );
    expect(error).toMatchObject({ _tag: "Forbidden" });
    await expectUnchanged();
  });

  it("the member is no longer an admin", async () => {
    const error = await failureOf(
      setUp("slack", "new", { ...again, as: { roles: ["member"] } }),
    );
    expect(error).toMatchObject({ _tag: "Forbidden" });
    await expectUnchanged();
  });

  it("the deployment no longer runs the connector", async () => {
    const error = await failureOf(
      setUp("slack", "new", { ...again, as: { connectors: "gong" } }),
    );
    expect(error).toMatchObject({ _tag: "BadRequest" });
    await expectUnchanged();
  });

  it("pear refuses the code", async () => {
    const { state } = await start("slack");
    const error = await failureOf(
      run(completeSetup({ state, code: "unknown", iss: PEAR })),
    );
    expect(error).toMatchObject({ _tag: "BadRequest" });
    await expectUnchanged();
  });
});

it("leaves every other sign-in to the app's own client", async () => {
  const { state } = await start("slack");
  const [row] = await getDb(env).select().from(oauthStates);
  expect(row!.key).toBe(state);
  expect(
    await run(completeSetup({ state: "another", code: "c", iss: PEAR })),
  ).toBeUndefined();
  expect(await run(completeSetup({ code: "c" }))).toBeUndefined();
});

// failureOf is what a promise rejects with.
const failureOf = (what: Promise<unknown>) =>
  what.then(
    () => expect.fail("it succeeded"),
    (error: unknown) => error,
  );

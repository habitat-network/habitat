import type { DidString } from "@atproto/syntax";
import { assert, describe, expect, it } from "@effect/vitest";
import { Effect, Exit, Fiber, type Layer, Logger } from "effect";
import { TestClock } from "effect/testing";
import {
  LINKS_PARTLY_SAVED,
  notRead,
  ownNotRead,
  SHARING_NOT_SAVED,
  SIGN_IN_AGAIN,
  UNREACHABLE,
  UNREAD_ROLES,
} from "@/lib/connectors";
import {
  notSavedLine,
  PICK_ORG,
  UNSURE_SAVED,
} from "@/lib/salesforceConnector";
import { connectorsUrl } from "@/server/connectors";
import {
  chooseGongSince,
  chooseSalesforceObjects,
  chooseSalesforceOrg,
  gongView,
  linkUsers,
  listConnectors,
  notionView,
  salesforceView,
  setMyShared,
  sourceView,
  startSetup,
  syncConnector,
} from "@/server/connectorViews";
import { type AppError, userMessage } from "@/server/effect/errors";
import {
  ADMIN,
  CONNECTORS_URL,
  done,
  FakeConnectors,
  MEMBER,
  ORG,
  refuse,
} from "./fakeConnectors";
import type { FakeRequest } from "./fakeXrpc";

type Services = Layer.Success<ReturnType<FakeConnectors["layer"]>>;

const RUNNING = { status: "running", users: [], identities: [] };
const ANN = "did:plc:ann" as DidString;
const NOW = new Date().toISOString();

const GONG = {
  since: "2026-01-01T00:00:00.000Z",
  firstSyncDone: false,
  requestsToday: 0,
  passes: [],
};
const SALESFORCE = {
  orgs: [{ id: "00D1", name: "Acme", sandbox: false, members: 1 }],
  org: "00D1",
  objects: [
    {
      name: "Case",
      label: "The Case",
      custom: false,
      chosen: false,
      standard: true,
    },
  ],
  connections: [],
  isLoading: false,
  calls: { today: 0, allowed: 0 },
};

function setup(answers: FakeConnectors["answers"] = {}) {
  const fake = new FakeConnectors();
  fake.answers = answers;
  const run = <A>(effect: Effect.Effect<A, AppError, Services>) =>
    Effect.runPromise(effect.pipe(Effect.provide(fake.layer())));
  // What the page is told of a failure.
  const said = async <A>(effect: Effect.Effect<A, AppError, Services>) =>
    run(Effect.flip(effect).pipe(Effect.map(userMessage)));
  return { fake, run, said };
}

const connection = (over: object = {}) => ({
  id: "c1",
  provider: "notion.com",
  name: "Notion",
  owner: "member",
  ownClient: false,
  status: "active",
  account: "Ann's Notion",
  shared: true,
  ...over,
});

describe("the service", () => {
  // Where the service is when the deployment says value, and what that logs.
  const where = async (value: string) => {
    const logged: string[] = [];
    const logger = Logger.make(({ logLevel }) => void logged.push(logLevel));
    const url = await Effect.runPromise(
      connectorsUrl.pipe(
        Effect.provide(
          new FakeConnectors().layer({ APP_CONNECTORS_URL: value }),
        ),
        Effect.provide(Logger.layer([logger])),
      ),
    );
    return { origin: url?.origin, logged };
  };

  it("is there only when the deployment names it", async () => {
    expect(await where("")).toEqual({ origin: undefined, logged: [] });
    expect(await where(`${CONNECTORS_URL}/`)).toEqual({
      origin: CONNECTORS_URL,
      logged: [],
    });
  });

  it.each(["connectors.example", "localhost:8787", "https://"])(
    "is not there when the deployment misspells it, which is logged: %s",
    async (value) => {
      expect(await where(value)).toEqual({
        origin: undefined,
        logged: ["Error"],
      });
    },
  );

  it("is not called when the deployment names none", async () => {
    const { fake } = setup({ list: { connectors: [] } });
    const exit = await Effect.runPromiseExit(
      listConnectors(MEMBER, ORG).pipe(
        Effect.provide(fake.layer({ APP_CONNECTORS_URL: "" })),
      ),
    );
    expect(Exit.isFailure(exit)).toBe(true);
    expect(fake.requests).toEqual([]);
  });

  // Each function's one call, as the signed-in member. The fake answers only
  // calls that name the service (did:web of its host, #habitat_connectors).
  const answers = {
    list: { connectors: [] },
    startSetup: { url: `${CONNECTORS_URL}/setup?token=t` },
    getConnector: RUNNING,
    linkUsers: { linked: 1 },
    sync: {},
    refreshConnections: done,
    "gong.setSince": done,
    "salesforce.setOrg": {},
    "salesforce.setObjects": { hours: 3 },
  };
  it.each([
    ["list", MEMBER, listConnectors(MEMBER, ORG), {}],
    [
      "startSetup",
      ADMIN,
      startSetup(ADMIN, ORG, "slack"),
      {
        connector: "slack",
        returnTo: `https://app.example/g/${ORG}/connectors`,
      },
    ],
    [
      "getConnector",
      ADMIN,
      sourceView(ADMIN, ORG, "github"),
      { connector: "github" },
    ],
    [
      "linkUsers",
      ADMIN,
      linkUsers(ADMIN, ORG, "slack", { U1: ANN }),
      {
        connector: "slack",
        identities: [{ sourceUser: "U1", member: ANN }],
      },
    ],
    ["sync", ADMIN, syncConnector(ADMIN, ORG, "drive"), { connector: "drive" }],
    [
      "gong.setSince",
      ADMIN,
      chooseGongSince(ADMIN, ORG, "2026-01-01T00:00:00.000Z"),
      { since: "2026-01-01T00:00:00.000Z" },
    ],
    [
      "salesforce.setOrg",
      ADMIN,
      chooseSalesforceOrg(ADMIN, ORG, "00D2", "00D1"),
      { id: "00D2", replaces: "00D1" },
    ],
    [
      "salesforce.setOrg",
      ADMIN,
      chooseSalesforceOrg(ADMIN, ORG, "00D2", null),
      { id: "00D2" },
    ],
    [
      "salesforce.setObjects",
      ADMIN,
      chooseSalesforceObjects(ADMIN, ORG, "00D1", ["Case"], ["Lead"]),
      { mirrored: "00D1", objects: ["Case"], removes: ["Lead"] },
    ],
  ] as [
    string,
    DidString,
    Effect.Effect<unknown, AppError, Services>,
    object,
  ][])(
    "is asked for %s as the member, through their PDS",
    async (method, did, effect, input) => {
      const { fake, run } = setup(answers);
      await run(effect);
      expect(fake.asked).toEqual([
        { method, as: `user ${did}`, input: { org: ORG, ...input } },
      ]);
    },
  );

  it("is asked nothing that only an admin may, for a member who is none", async () => {
    const { fake, said } = setup(answers);
    for (const effect of [
      startSetup(MEMBER, ORG, "slack"),
      sourceView(MEMBER, ORG, "slack"),
      gongView(MEMBER, ORG),
      linkUsers(MEMBER, ORG, "slack", {}),
      syncConnector(MEMBER, ORG, "drive"),
      chooseGongSince(MEMBER, ORG, NOW),
      chooseSalesforceOrg(MEMBER, ORG, "00D1", null),
      chooseSalesforceObjects(MEMBER, ORG, "00D1", [], []),
    ] as Effect.Effect<unknown, AppError, Services>[]) {
      expect(await said(effect)).toBe(
        "Your roles don't let you configure this group's connectors.",
      );
    }
    expect(fake.requests).toEqual([]);
  });
});

describe("a call that fails", () => {
  const list = listConnectors(MEMBER, ORG);

  it.each([
    ["an error of the service", refuse("Unavailable", 503)],
    ["no JSON", () => new Response("<h1>Bad gateway</h1>", { status: 502 })],
    ["a body that does not fit", { connectors: [{ id: 5 }] }],
    ["another service's page", () => new Response("hello")],
    ["a PDS that finds no service", refuse("InvalidRequest", 400)],
    // The token of the PDS, not the member's session: nobody is signed out.
    ["a refused token", refuse("BadJwt", 401)],
    [
      "no connection",
      () => {
        throw new TypeError("fetch failed");
      },
    ],
  ])("says that connectors can't be reached: %s", async (_, answer) => {
    expect(await setup({ list: answer }).said(list)).toBe(UNREACHABLE);
  });

  it.effect("says so after ten seconds without an answer", () => {
    const fake = new FakeConnectors();
    fake.answers = { list: () => new Promise<Response>(() => {}) };
    return Effect.gen(function* () {
      const fiber = yield* Effect.forkChild(Effect.flip(list));
      yield* TestClock.adjust("9 seconds");
      assert.isUndefined(fiber.pollUnsafe());
      yield* TestClock.adjust("1 second");
      assert.strictEqual(userMessage(yield* Fiber.join(fiber)), UNREACHABLE);
    }).pipe(Effect.provide(fake.layer()));
  });

  it("says that a request was not accepted, with the reason in the log", async () => {
    const reason = "identities must not repeat a sourceUser";
    const fake = new FakeConnectors();
    fake.answers.linkUsers = refuse("InvalidRequest", 400, reason);
    const logged: string[] = [];
    const logger = Logger.map(Logger.formatJson, (line) => {
      logged.push(line);
    });
    const error = await Effect.runPromise(
      Effect.flip(linkUsers(ADMIN, ORG, "slack", { U1: ANN })).pipe(
        Effect.provide(fake.layer()),
        Effect.provide(Logger.layer([logger])),
      ),
    );
    expect(userMessage(error)).toBe(
      "Habitat didn't accept this request. Nothing changed.",
    );
    expect(logged.join()).toContain(reason);
  });

  it("tells a member whose session lacks the permission to sign in again", async () => {
    const { said } = setup({ list: refuse("ScopeMissingError", 403) });
    expect(await said(list)).toBe(SIGN_IN_AGAIN);
  });

  it("tells the service's own refusal from that, whatever its message", async () => {
    const refusal = refuse(
      "Forbidden",
      403,
      "the token's scopes do not cover this",
    );
    const { said } = setup({ list: refusal, sync: refusal });
    expect(await said(list)).toBe(
      "Only members of this group can see its connectors.",
    );
    expect(await said(syncConnector(ADMIN, ORG, "drive"))).toBe(
      "Your roles don't let you configure this group's connectors.",
    );
  });
});

describe("setting a connector up", () => {
  const start = startSetup(ADMIN, ORG, "slack");

  it("answers where the browser goes", async () => {
    const url = `${CONNECTORS_URL}/setup?token=t`;
    expect(await setup({ startSetup: { url } }).run(start)).toEqual({
      redirectUrl: url,
    });
  });

  it.each([
    "https://evil.example/setup",
    "https://connectors.example.evil.example/setup",
    "http://connectors.example/setup",
    "javascript:alert(1)",
    "https://[nowhere/setup",
  ])("refuses to send it anywhere else: %s", async (url) => {
    expect(await setup({ startSetup: { url } }).said(start)).toBe(UNREACHABLE);
  });

  it.each([
    ["UnknownConnector", "Habitat has no such connector here."],
    [
      "UnknownOrg",
      "Connectors can't be set up for this group, as another Habitat hosts it.",
    ],
    [
      "ReturnToNotAllowed",
      "Connectors can't be set up from this address of the app.",
    ],
  ])("says why it can't be: %s", async (error, line) => {
    expect(await setup({ startSetup: refuse(error) }).said(start)).toBe(line);
  });
});

describe("a source's connector", () => {
  const view = sourceView(ADMIN, ORG, "slack");
  const users = [
    { id: "U1", name: "Ann", email: "ann@example.com" },
    { id: "U2", name: "Bo" },
  ];

  it("shows its connection, and its users with their links", async () => {
    const { fake, run } = setup({
      getConnector: {
        ...RUNNING,
        connection: "c1",
        sharedApp: true,
        users,
        identities: [{ sourceUser: "U1", member: ANN }],
      },
    });
    fake.pear["network.habitat.credential.listProviders"] = {
      providers: [
        {
          id: "slack.com",
          name: "Slack",
          connect: "redirect",
          mcp: false,
          available: false,
          orgConnect: "redirect",
          orgAvailable: true,
        },
      ],
    };
    expect(await run(view)).toEqual({
      status: "running",
      available: true,
      connection: "c1",
      sharedApp: true,
      users: [users[0], { id: "U2", name: "Bo", email: "" }],
      usersError: null,
      identities: { U1: ANN },
    });
  });

  it("says why its users could not be listed, and shows the rest", async () => {
    const { run } = setup({
      getConnector: { ...RUNNING, usersError: "the source asked for a pause" },
    });
    expect(await run(view)).toMatchObject({
      status: "running",
      usersError: "listing the workspace's users: the source asked for a pause",
    });
  });

  it("is not set up where the group has no connector at all", async () => {
    const { run } = setup({ getConnector: refuse("NotSetUp") });
    expect(await run(view)).toMatchObject({ status: "notSetUp", users: [] });
  });

  it("is shown when pear can't tell whether it can be connected", async () => {
    const { fake, run } = setup({ getConnector: RUNNING });
    fake.pear = {};
    expect(await run(view)).toMatchObject({
      status: "running",
      available: false,
    });
  });

  it("says in the app's words that the caller's roles can't be read", async () => {
    const { fake, said } = setup({ getConnector: RUNNING });
    fake.rolesFail = true;
    for (const effect of [
      view,
      notionView(ADMIN, ORG),
      salesforceView(ADMIN, ORG),
    ] as Effect.Effect<unknown, AppError, Services>[]) {
      expect(await said(effect)).toBe(UNREAD_ROLES);
    }
  });

  it.each([
    ["can't be read", refuse("Unavailable", 503)],
    ["has a status that is new to this app", { ...RUNNING, status: "resting" }],
  ])("has an unknown state when it %s", async (_, getConnector) => {
    expect(await setup({ getConnector }).run(view)).toMatchObject({
      status: "unknown",
    });
  });

  it("failing leaves the others", async () => {
    const { run } = setup({
      getConnector: (req: FakeRequest) =>
        req.path.includes("connector=slack")
          ? refuse("Unavailable", 503)()
          : Response.json(RUNNING),
    });
    expect((await run(view)).status).toBe("unknown");
    expect((await run(sourceView(ADMIN, ORG, "github"))).status).toBe(
      "running",
    );
  });

  it("links Drive's users by email in lower case, each once", async () => {
    const { fake, run } = setup({ linkUsers: { linked: 1 } });
    await run(
      linkUsers(ADMIN, ORG, "drive", {
        " Ann@Example.com": MEMBER,
        "ann@example.com": ANN,
      }),
    );
    expect(fake.asked[0]?.input).toMatchObject({
      identities: [{ sourceUser: "ann@example.com", member: ANN }],
    });
  });

  it("sends only the changes to its links, in batches the service takes", async () => {
    // The service's links, as linkUsers changes them.
    const links = new Map<string, string>([["U1", ANN]]);
    let calls = 0;
    const { run } = setup({
      linkUsers: (req) => {
        const { identities } = JSON.parse(String(req.init.body)) as {
          identities: { sourceUser: string; member?: string }[];
        };
        calls++;
        if (identities.length > 1000) return refuse("InvalidRequest")();
        for (const { sourceUser, member } of identities) {
          if (member) links.set(sourceUser, member);
          else links.delete(sourceUser);
        }
        return Response.json({ linked: identities.length });
      },
    });
    // Linked by someone else, after the page read the list.
    links.set("U2", MEMBER);
    const added = Object.fromEntries(
      Array.from({ length: 1000 }, (_, i) => [`new${i}`, ANN]),
    );
    expect(
      await run(linkUsers(ADMIN, ORG, "slack", { U1: null, ...added })),
    ).toEqual({ linked: 1001 });
    expect(calls).toBe(2);
    expect(links.get("U1")).toBeUndefined();
    expect(links.get("U2")).toBe(MEMBER);
    expect(links.size).toBe(1001);

    await run(linkUsers(ADMIN, ORG, "slack", {}));
    expect(calls).toBe(2);
  });

  it("says that some links were saved when a later batch fails", async () => {
    let calls = 0;
    const { said } = setup({
      linkUsers: () =>
        ++calls === 1
          ? Response.json({ linked: 1000 })
          : refuse("Unavailable", 503)(),
    });
    const changes = Object.fromEntries(
      Array.from({ length: 1001 }, (_, i) => [`U${i}`, ANN]),
    );
    expect(await said(linkUsers(ADMIN, ORG, "slack", changes))).toBe(
      LINKS_PARTLY_SAVED,
    );
  });

  it("that does not run can't be linked or synced", async () => {
    const { said } = setup({
      linkUsers: refuse("NotSetUp"),
      sync: refuse("NotSetUp"),
    });
    expect(await said(linkUsers(ADMIN, ORG, "slack", { U1: ANN }))).toBe(
      "Start the Slack connector before linking its users.",
    );
    expect(await said(linkUsers(ADMIN, ORG, "reference", { U1: ANN }))).toBe(
      "Start the connector before linking its users.",
    );
    expect(await said(syncConnector(ADMIN, ORG, "drive"))).toBe(
      "Start the Drive connector before syncing it.",
    );
  });

  it("says why a sync has to wait", async () => {
    const { run } = setup({ sync: { waits: { reason: "budget" } } });
    expect(await run(syncConnector(ADMIN, ORG, "salesforce"))).toEqual({
      waits:
        "Waiting: Habitat's share of Salesforce API calls is used up for now.",
    });
    expect(
      await setup({ sync: {} }).run(syncConnector(ADMIN, ORG, "gong")),
    ).toEqual({ waits: null });
  });
});

describe("the Gong connector", () => {
  const view = gongView(ADMIN, ORG);

  it("shows how far it is and how far back it goes", async () => {
    const { run } = setup({ getConnector: RUNNING, "gong.getStatus": GONG });
    const { mirrored, statusError } = await run(view);
    expect(mirrored?.since).toBe(GONG.since);
    expect(mirrored?.progress.length).toBeGreaterThan(0);
    expect(statusError).toBeNull();
  });

  it("shows none of that when it does not run", async () => {
    const { run } = setup({
      getConnector: { ...RUNNING, status: "noConnection" },
      "gong.getStatus": refuse("NotSetUp"),
    });
    expect(await run(view)).toMatchObject({
      status: "noConnection",
      mirrored: null,
      statusError: null,
    });
  });

  it("still shows its users when how far it is can't be read", async () => {
    const { run } = setup({
      getConnector: { ...RUNNING, users: [{ id: "g1", name: "Ann" }] },
      "gong.getStatus": refuse("Unavailable", 503),
    });
    expect(await run(view)).toMatchObject({
      users: [{ id: "g1", name: "Ann", email: "" }],
      mirrored: null,
      statusError: notRead("Gong"),
    });
  });

  it.each([
    ["not a date", {}],
    [NOW, { "gong.setSince": refuse("InvalidSince") }],
  ])("refuses a date it can't go back to: %s", async (since, answers) => {
    expect(await setup(answers).said(chooseGongSince(ADMIN, ORG, since))).toBe(
      "Choose a date from 2015 on that isn't in the future.",
    );
  });
});

describe("the Notion connector", () => {
  it("shows a member their own connection and who shared, by member methods", async () => {
    const { fake, run } = setup({
      "notion.getStatus": {
        sharedMembers: [{ member: ANN, account: "Ann" }, { member: MEMBER }],
      },
    });
    fake.pear["network.habitat.credential.listConnections"] = {
      connections: [
        connection({ id: "old", status: "revoked", shared: false }),
        connection(),
        connection({ id: "org's", owner: "org" }),
      ],
    };
    expect(await run(notionView(MEMBER, ORG))).toMatchObject({
      available: false,
      connected: true,
      error: null,
      canSync: false,
      sharedMembers: [
        { did: ANN, account: "Ann" },
        { did: MEMBER, account: null },
      ],
      myConnection: {
        id: "c1",
        account: "Ann's Notion",
        status: "active",
        shared: true,
      },
    });
    expect(fake.asked.map((a) => a.method)).toEqual(["notion.getStatus"]);
  });

  it("does not run where it is not set up", async () => {
    const { run } = setup({ "notion.getStatus": refuse("NotSetUp") });
    expect(await run(notionView(ADMIN, ORG))).toMatchObject({
      connected: false,
      canSync: true,
      error: null,
    });
  });

  it("shows the member's own connection when it can't be read itself", async () => {
    const { fake, run } = setup({
      "notion.getStatus": refuse("Unavailable", 503),
    });
    fake.pear["network.habitat.credential.listConnections"] = {
      connections: [connection()],
    };
    expect(await run(notionView(MEMBER, ORG))).toMatchObject({
      connected: false,
      error: notRead("Notion"),
      myConnection: { id: "c1" },
    });
  });

  it("is shown when pear can't be read", async () => {
    const { fake, run } = setup({ "notion.getStatus": { sharedMembers: [] } });
    fake.pear = {};
    expect(await run(notionView(MEMBER, ORG))).toMatchObject({
      connected: true,
      available: false,
      myConnection: null,
      myConnectionError: ownNotRead("Notion"),
    });
  });

  it("links to pear's page for the member's own, shared account", async () => {
    const { run } = setup({ "notion.getStatus": refuse("NotSetUp") });
    const url = new URL((await run(notionView(MEMBER, ORG))).connectUrl);
    expect(url.origin + url.pathname).toBe(
      "https://pear.example/ui/connections/connect",
    );
    expect(Object.fromEntries(url.searchParams)).toEqual({
      provider: "notion.com",
      org: ORG,
      owner: "member",
      share: "1",
      client_id: expect.stringContaining("https://app.example/"),
      return_to: `https://app.example/g/${ORG}/connectors?connector=notion`,
      login_hint: MEMBER,
    });
  });
});

describe("the Salesforce connector", () => {
  it("shows a member their own connection, and asks nothing else", async () => {
    const own = { state: "reading", failsOthers: true };
    const { fake, run } = setup({
      "salesforce.getOwnStatus": { isLoading: true, own },
      "salesforce.getStatus": SALESFORCE,
    });
    const view = await run(salesforceView(MEMBER, ORG));
    expect(view).toMatchObject({
      connected: true,
      canConfigure: false,
      own,
      isLoading: true,
      admin: null,
    });
    expect(new URL(view.connectSandboxUrl).searchParams.get("login_host")).toBe(
      "test.salesforce.com",
    );
    expect(fake.asked.map((a) => a.method)).toEqual([
      "salesforce.getOwnStatus",
    ]);
  });

  it("shows an admin the organizations and objects too", async () => {
    const { run } = setup({
      "salesforce.getOwnStatus": { isLoading: false },
      "salesforce.getStatus": SALESFORCE,
    });
    expect(await run(salesforceView(ADMIN, ORG))).toMatchObject({
      connected: true,
      own: null,
      admin: { org: "00D1", orgs: SALESFORCE.orgs, members: [] },
    });
  });

  it.each([
    ["does not run", refuse("NotSetUp"), null],
    ["can't be read", refuse("Unavailable", 503), notRead("Salesforce")],
  ])("shows the connections when it %s", async (_, answer, error) => {
    const { fake, run } = setup({
      "salesforce.getOwnStatus": answer,
      "salesforce.getStatus": answer,
    });
    fake.pear["network.habitat.credential.listConnections"] = {
      connections: [connection({ provider: "salesforce.com" })],
    };
    expect(await run(salesforceView(ADMIN, ORG))).toMatchObject({
      connected: false,
      error,
      myConnections: [{ id: "c1" }],
      admin: null,
    });
  });

  const pick = chooseSalesforceOrg(ADMIN, ORG, "00D2", "00D1");
  const refused = (reason: string, over: object = {}) => ({
    refused: { reason, objects: [], ...over },
  });

  it("says that nothing was picked", async () => {
    const { said } = setup({ "salesforce.setOrg": refused("changed") });
    expect(await said(pick)).toMatch(/^Someone else changed what is mirrored/);
    expect(
      await setup({ "salesforce.setOrg": refused("orgGone") }).said(pick),
    ).toMatch(/^No shared connection belongs to/);
  });

  it("says that the usual objects were not chosen for what was picked", async () => {
    const { run } = setup({
      "salesforce.setOrg": refused("tooLong", { hours: 15 }),
    });
    expect((await run(pick)).refused).toMatch(
      /^The organization is picked, but the usual objects were not chosen for you, .* about 15 hours /,
    );
    expect(await setup({ "salesforce.setOrg": {} }).run(pick)).toEqual({
      refused: null,
    });
  });

  const choose = chooseSalesforceObjects(ADMIN, ORG, "00D1", ["Case"], []);

  it("says how long the objects take, or why they were refused", async () => {
    const answered = (answer: object) =>
      setup({ "salesforce.setObjects": answer });
    expect(await answered({ hours: 0 }).run(choose)).toEqual({ hours: 0 });
    expect(await answered({}).run(choose)).toEqual({ hours: null });
    expect(await answered(refused("noOrg")).said(choose)).toBe(PICK_ORG);
    expect(
      await answered(refused("notOffered", { objects: ["Feed"] })).said(choose),
    ).toBe("These can't be mirrored: Feed.");
  });

  // How the member's PDS answers a call whose service sends nothing for too
  // long: the reference PDS as when it can't be reached at all, and pear.
  it.each([
    ["UpstreamFailure", 502, "Upstream service unreachable"],
    ["UpstreamTimeout", 504, "Upstream service timed out"],
  ])(
    "may have saved a choice that the PDS cut off: %s",
    async (error, status, message) => {
      const cutOff = refuse(error, status, message);
      const { said } = setup({
        "salesforce.setOrg": cutOff,
        "salesforce.setObjects": cutOff,
      });
      expect(await said(pick)).toBe(UNSURE_SAVED);
      expect(await said(choose)).toBe(UNSURE_SAVED);
    },
  );

  it("says what is saved when the records were not counted in time", async () => {
    const { run, said } = setup({
      "salesforce.setOrg": refused("notCounted"),
      "salesforce.setObjects": refused("notCounted"),
    });
    expect(await run(pick)).toEqual({
      refused:
        "The organization is picked, but the usual objects were not chosen for you, so nothing is mirrored yet. The records could not be counted now. Try again later.",
    });
    expect(notSavedLine(await said(choose))).toBe(
      "Not saved. The records could not be counted now. Try again later.",
    );
  });

  it("does not run: says to start it first", async () => {
    const { said } = setup({
      "salesforce.setOrg": refuse("NotSetUp"),
      "salesforce.setObjects": refuse("NotSetUp"),
    });
    expect(await said(pick)).toBe(
      "Start the Salesforce connector before picking an organization.",
    );
    expect(await said(choose)).toBe(
      "Start the Salesforce connector before choosing objects.",
    );
  });

  it.effect("has longer to count records, and may have saved them", () => {
    const fake = new FakeConnectors();
    fake.answers = {
      "salesforce.setObjects": () => new Promise<Response>(() => {}),
    };
    return Effect.gen(function* () {
      const fiber = yield* Effect.forkChild(Effect.flip(choose));
      yield* TestClock.adjust("30 seconds");
      assert.isUndefined(fiber.pollUnsafe());
      yield* TestClock.adjust("5 seconds");
      assert.strictEqual(userMessage(yield* Fiber.join(fiber)), UNSURE_SAVED);
    }).pipe(Effect.provide(fake.layer()));
  });
});

describe("sharing one's own connection", () => {
  const SET_SHARED = "network.habitat.credential.setShared";
  const share = (shared: boolean) =>
    setMyShared(MEMBER, ORG, "notion", "c1", shared);

  it.each([true, false])(
    "is set at pear to %s, and the connector told",
    async (shared) => {
      const { fake, run } = setup({ refreshConnections: done });
      let set: unknown;
      fake.pear[SET_SHARED] = (req) => {
        expect(fake.asked).toEqual([]);
        set = JSON.parse(String(req.init.body));
        return Response.json({});
      };
      expect(await run(share(shared))).toEqual({ shared });
      expect(set).toEqual({ org: ORG, id: "c1", shared });
      expect(fake.asked).toEqual([
        {
          method: "refreshConnections",
          as: `user ${MEMBER}`,
          input: { org: ORG, connector: "notion" },
        },
      ]);
    },
  );

  it.each([
    ["does not run", refuse("NotSetUp")],
    ["can't be reached", refuse("Unavailable", 503)],
    ["needs a new sign-in", refuse("ScopeMissingError", 403)],
  ])("is done also when the connector %s", async (_, answer) => {
    const { fake, run } = setup({ refreshConnections: answer });
    fake.pear[SET_SHARED] = {};
    expect(await run(share(true))).toEqual({ shared: true });
    expect(fake.asked).toHaveLength(1);
  });

  it("tells the connector nothing when pear refuses", async () => {
    const { fake, said } = setup({ refreshConnections: done });
    fake.pear[SET_SHARED] = refuse("ConnectionNotFound");
    expect(await said(share(true))).toBe(SHARING_NOT_SAVED);
    expect(fake.asked).toEqual([]);
  });

  it.effect("waits only shortly for a connector that does not answer", () => {
    const fake = new FakeConnectors();
    fake.answers = {
      refreshConnections: () => new Promise<Response>(() => {}),
    };
    fake.pear[SET_SHARED] = {};
    return Effect.gen(function* () {
      const fiber = yield* Effect.forkChild(share(true));
      yield* TestClock.adjust("3 seconds");
      assert.deepStrictEqual(yield* Fiber.join(fiber), { shared: true });
    }).pipe(Effect.provide(fake.layer()));
  });
});

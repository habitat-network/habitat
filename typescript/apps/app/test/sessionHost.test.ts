import { env } from "cloudflare:workers";
import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import { setupServer } from "msw/node";
import { http, HttpResponse } from "msw";
import { sessionAgent, SessionUnavailable } from "../src/server/sessions";
import { TEST_DID_HEADER, TEST_MANAGER_HEADER, managers } from "./fakeOAuth";
import { warmHabitat } from "./warmHabitat";

vi.mock("../src/server/oauth", () => import("./fakeOAuth"));

beforeAll(warmHabitat, 60_000);

const MEMBER = "did:plc:member1";
const ORG = "did:web:org.example";

const server = setupServer();
beforeEach(() => {
  managers.clear();
  server.listen({ onUnhandledRequest: "error" });
});
afterEach(() => {
  server.resetHandlers();
  server.close();
});

describe("sessionAgent", () => {
  it("makes the call as the session, with its method, headers and body", async () => {
    let seen:
      { did: string | null; type: string | null; body: unknown } | undefined;
    server.use(
      http.post("http://pds.test/xrpc/x.y.z", async ({ request }) => {
        seen = {
          did: request.headers.get(TEST_DID_HEADER),
          type: request.headers.get("content-type"),
          body: await request.json(),
        };
        return HttpResponse.json({ ok: true });
      }),
    );
    const res = await sessionAgent(env, MEMBER).fetchHandler("/xrpc/x.y.z", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ a: 1 }),
    });
    expect(await res.json()).toEqual({ ok: true });
    expect(seen).toEqual({
      did: MEMBER,
      type: "application/json",
      body: { a: 1 },
    });
  });

  it("passes a non-2xx answer through as it is", async () => {
    server.use(
      http.get("http://pds.test/xrpc/x.y.z", () =>
        HttpResponse.json({ error: "Nope" }, { status: 400 }),
      ),
    );
    const res = await sessionAgent(env, MEMBER).fetchHandler("/xrpc/x.y.z");
    expect(res.status).toBe(400);
  });

  it("uses the group session a member authorized when given a manager", async () => {
    managers.add(`${MEMBER}|${ORG}`);
    let manager: string | null = null;
    server.use(
      http.get("http://pds.test/xrpc/x.y.z", ({ request }) => {
        manager = request.headers.get(TEST_MANAGER_HEADER);
        return HttpResponse.json({});
      }),
    );
    await sessionAgent(env, ORG, MEMBER).fetchHandler("/xrpc/x.y.z");
    expect(manager).toBe(MEMBER);
  });

  it("rejects with SessionUnavailable when there is no such session", async () => {
    const agent = sessionAgent(env, ORG, MEMBER);
    await expect(agent.fetchHandler("/xrpc/x.y.z")).rejects.toBeInstanceOf(
      SessionUnavailable,
    );
    expect(await agent.status()).toEqual({
      unavailable: expect.stringMatching(/no session/),
    });
  });
});

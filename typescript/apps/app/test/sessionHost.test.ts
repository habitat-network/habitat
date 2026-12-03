import { env } from "cloudflare:workers";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setupServer } from "msw/node";
import { http, HttpResponse } from "msw";
import { sessionAgent, SessionUnavailable } from "../src/server/sessions";
import { missingSessions, TEST_DID_HEADER } from "./fakeOAuth";

vi.mock("../src/server/oauth", () => import("./fakeOAuth"));

const MEMBER = "did:plc:member1";
const ORG = "did:web:org.example";

const server = setupServer();
beforeEach(() => {
  missingSessions.clear();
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

  it("rejects with SessionUnavailable when there is no such session", async () => {
    missingSessions.add(ORG);
    const agent = sessionAgent(env, ORG);
    await expect(agent.fetchHandler("/xrpc/x.y.z")).rejects.toBeInstanceOf(
      SessionUnavailable,
    );
    expect(await agent.status()).toEqual({
      unavailable: expect.stringMatching(/no session/),
    });
  });
});

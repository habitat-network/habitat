import { afterEach, describe, expect, it } from "vitest";

import type { SourceFetch } from "@habitat-network/connector-sdk";

import { GongClient } from "../src/source.ts";
import { startFakeGong, type FakeGongServer } from "../src/testing/server.ts";

const CLIENT = { clientId: "gong-client", clientSecret: "gong-secret" };
const REDIRECT = "https://pear.example/oauth/credential-callback";

let servers: FakeGongServer[] = [];
afterEach(async () => {
  await Promise.all(servers.map((s) => s.close()));
  servers = [];
});

async function start(): Promise<FakeGongServer> {
  const s = await startFakeGong({ client: CLIENT });
  servers.push(s);
  return s;
}

const post = (s: FakeGongServer, path: string, body: unknown) =>
  fetch(`${s.url}${path}`, { method: "POST", body: JSON.stringify(body) }).then(
    (r) => r.json() as Promise<any>,
  );

async function authorize(s: FakeGongServer): Promise<URL> {
  const auth = new URL(`${s.url}/oauth2/authorize`);
  auth.search = new URLSearchParams({
    client_id: CLIENT.clientId,
    response_type: "code",
    scope: "api:users:read api:calls:read:extensive",
    redirect_uri: REDIRECT,
    state: "st",
  }).toString();
  const res = await fetch(auth, { redirect: "manual" });
  expect(res.status).toBe(302);
  return new URL(res.headers.get("location")!);
}

const tokenRequest = (
  s: FakeGongServer,
  form: Record<string, string>,
  secret = CLIENT.clientSecret,
) =>
  fetch(`${s.url}/oauth2/generate-customer-token`, {
    method: "POST",
    headers: { authorization: `Basic ${btoa(`${CLIENT.clientId}:${secret}`)}` },
    body: new URLSearchParams(form),
  });

const exchange = (s: FakeGongServer, code: string) =>
  tokenRequest(s, { grant_type: "authorization_code", code, redirect_uri: REDIRECT });

/** The source as pear's proxy would give it, with this token. */
const sourceWith =
  (s: FakeGongServer, token: string): SourceFetch =>
  (path, init = {}) =>
    fetch(`${s.url}${path}`, {
      method: init.method,
      headers: { ...init.headers, authorization: `Bearer ${token}` },
      body: init.body,
    });

describe("fake Gong server", () => {
  it("signs in, trades the code once, and refreshes", async () => {
    const s = await start();
    const back = await authorize(s);
    expect(back.origin + back.pathname).toBe(REDIRECT);
    expect(back.searchParams.get("state")).toBe("st");
    const code = back.searchParams.get("code")!;
    const answer = await exchange(s, code);
    expect(answer.status).toBe(200);
    const token = (await answer.json()) as any;
    // Pear takes the company's API base URL only over https, and here only on the fake's own host.
    expect(token).toMatchObject({
      token_type: "Bearer",
      expires_in: 86400,
      scope: "api:users:read api:calls:read:extensive",
      api_base_url_for_customer: s.url.replace("http:", "https:"),
    });
    expect((await exchange(s, code)).status).toBe(400);

    const refresh = { grant_type: "refresh_token", refresh_token: token.refresh_token };
    const refreshed = (await (await tokenRequest(s, refresh)).json()) as any;
    expect(refreshed.access_token).not.toBe(token.access_token);
    expect((await tokenRequest(s, refresh)).status).toBe(400);
  });

  it("refuses a wrong client secret, and a request without a token", async () => {
    const s = await start();
    const refused = await tokenRequest(s, { grant_type: "refresh_token" }, "nope");
    expect(refused.status).toBe(401);
    await expect(new GongClient(sourceWith(s, "nope")).users()).rejects.toMatchObject({
      status: 401,
    });
  });

  it("serves a signed-in client what the admin API added", async () => {
    const s = await start();
    const { id: manager } = await post(s, "/admin/users", { emailAddress: "m@example.com" });
    const { id: rep } = await post(s, "/admin/users", {
      emailAddress: "r@example.com",
      managerId: manager,
    });
    const { id: workspace } = await post(s, "/admin/workspaces", { id: "w2", name: "Sales" });
    expect(workspace).toBe("w2");
    const { id: profile } = await post(s, "/admin/profiles", {
      callsAccess: { permissionLevel: "report-to-them", teamLeadIds: [] },
      userIds: [manager],
    });
    const { id: call } = await post(s, "/admin/calls", {
      started: "2026-12-10T10:00:00Z",
      title: "Renewal",
      primaryUserId: rep,
      transcript: "Hello there",
    });
    await post(s, "/admin/scorecards", { callId: call, reviewedUserId: rep });

    const code = (await authorize(s)).searchParams.get("code")!;
    const { access_token } = (await (await exchange(s, code)).json()) as any;
    const client = new GongClient(sourceWith(s, access_token));
    const range = { from: "2026-12-01T00:00:00Z", to: "2026-12-31T00:00:00Z" };
    const read = async () => (await client.calls(range, false)).items;
    expect(await read()).toMatchObject([
      { metaData: { id: call, title: "Renewal", isPrivate: false, primaryUserId: rep } },
    ]);
    expect((await client.transcripts([call])).transcripts).toMatchObject([{ callId: call }]);
    expect((await client.answeredScorecards(range)).items).toMatchObject([{ callId: call }]);
    expect(await client.profileUsers(profile)).toEqual([manager]);
    expect((await client.workspaces()).map(({ name }) => name)).toEqual(["Main", "Sales"]);

    await post(s, "/admin/calls/private", { id: call, on: true });
    expect(await read()).toMatchObject([{ metaData: { id: call, isPrivate: true } }]);
  });
});

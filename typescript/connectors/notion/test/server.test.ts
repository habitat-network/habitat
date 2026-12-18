import { afterEach, describe, expect, it } from "vitest";

import { startFakeNotion, type FakeNotionServer } from "../src/testing/server.ts";

const CLIENT = { clientId: "notion-client", clientSecret: "notion-secret" };
const REDIRECT = "https://pear.example/oauth/credential-callback";

let servers: FakeNotionServer[] = [];
afterEach(async () => {
  await Promise.all(servers.map((s) => s.close()));
  servers = [];
});

async function start(): Promise<FakeNotionServer> {
  const s = await startFakeNotion({ client: CLIENT });
  servers.push(s);
  return s;
}

const post = (s: FakeNotionServer, path: string, body: unknown) =>
  fetch(`${s.url}${path}`, { method: "POST", body: JSON.stringify(body) }).then((r) => r.json() as Promise<any>);

async function authorize(s: FakeNotionServer): Promise<Response> {
  const auth = new URL(`${s.url}/v1/oauth/authorize`);
  auth.search = new URLSearchParams({
    client_id: CLIENT.clientId,
    response_type: "code",
    owner: "user",
    redirect_uri: REDIRECT,
    state: "st",
  }).toString();
  return fetch(auth, { redirect: "manual" });
}

const tokenRequest = (s: FakeNotionServer, body: Record<string, string>, secret = CLIENT.clientSecret) =>
  fetch(`${s.url}/v1/oauth/token`, {
    method: "POST",
    headers: {
      authorization: `Basic ${Buffer.from(`${CLIENT.clientId}:${secret}`).toString("base64")}`,
      "content-type": "application/json",
    },
    body: JSON.stringify(body),
  });

describe("fake Notion server", () => {
  it("signs in the next user, trades the code once for their token, and refreshes", async () => {
    const s = await start();
    await post(s, "/admin/users", { name: "Alice", email: "alice@example.com" });
    await post(s, "/admin/users", { name: "Bob", email: "bob@example.com" });
    // Two users and none chosen: nobody to sign in.
    expect((await authorize(s)).status).toBe(400);
    await post(s, "/admin/next-user", { email: "bob@example.com" });
    const res = await authorize(s);
    expect(res.status).toBe(302);
    const back = new URL(res.headers.get("location")!);
    expect(back.origin + back.pathname).toBe(REDIRECT);
    expect(back.searchParams.get("state")).toBe("st");
    const code = back.searchParams.get("code")!;

    const tok = await tokenRequest(s, { grant_type: "authorization_code", code, redirect_uri: REDIRECT });
    expect(tok.status).toBe(200);
    const body = (await tok.json()) as any;
    expect(body).toMatchObject({
      access_token: s.notion.tokenFor("bob@example.com"),
      token_type: "bearer",
      owner: { type: "user", user: { object: "user", name: "Bob", person: { email: "bob@example.com" } } },
    });
    expect(body.bot_id).toBeTruthy();
    expect(body.workspace_id).toBeTruthy();
    expect(
      (await tokenRequest(s, { grant_type: "authorization_code", code, redirect_uri: REDIRECT })).status,
    ).toBe(400);

    const refreshed = await tokenRequest(s, { grant_type: "refresh_token", refresh_token: body.refresh_token });
    expect(((await refreshed.json()) as any).access_token).toBe(body.access_token);

    const me = await fetch(`${s.url}/v1/users/me`, {
      headers: { authorization: `Bearer ${body.access_token}`, "notion-version": "2026-12-01" },
    }).then((r) => r.json() as Promise<any>);
    expect(me.bot.owner.user.person.email).toBe("bob@example.com");
  });

  it("refuses a wrong client secret", async () => {
    const s = await start();
    const res = await tokenRequest(s, { grant_type: "refresh_token", refresh_token: "x" }, "nope");
    expect(res.status).toBe(401);
  });

  it("serves search for each token, and changes the workspace through the admin API", async () => {
    const s = await start();
    await post(s, "/admin/users", { name: "Alice", email: "alice@example.com" });
    const { id: wiki } = await post(s, "/admin/pages", { title: "Wiki", text: "hello" });
    const { id: child } = await post(s, "/admin/pages", { title: "Child", parentId: wiki });
    await post(s, "/admin/share", { email: "alice@example.com", pageId: wiki });
    await post(s, "/admin/edit", { pageId: child, title: "Child v2" });
    const search = () =>
      fetch(`${s.url}/v1/search`, {
        method: "POST",
        headers: {
          authorization: `Bearer ${s.notion.tokenFor("alice@example.com")}`,
          "notion-version": "2026-12-01",
          "content-type": "application/json",
        },
        body: JSON.stringify({ filter: { property: "object", value: "page" } }),
      }).then((r) => r.json() as Promise<any>);
    const found = await search();
    expect(found.results.map((p: any) => p.properties.title.title[0].plain_text).sort()).toEqual(["Child v2", "Wiki"]);
    await post(s, "/admin/unshare", { email: "alice@example.com", pageId: wiki });
    expect((await search()).results).toEqual([]);
    expect(await fetch(`${s.url}/admin/app`).then((r) => r.json())).toMatchObject(CLIENT);
  });
});

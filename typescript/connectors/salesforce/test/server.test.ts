import { createHash, randomBytes } from "node:crypto";

import { afterEach, describe, expect, it } from "vitest";

import type { SourceFetch } from "@habitat-network/connector-sdk";

import { viewOf, type Describe } from "../src/objects.ts";
import { SalesforceClient } from "../src/source.ts";
import { startFakeSalesforce, type FakeSalesforceServer } from "../src/testing/server.ts";

const CLIENT = { clientId: "sf-client", clientSecret: "sf-secret" };
const REDIRECT = "https://pear.example/oauth/credential-callback";

let servers: FakeSalesforceServer[] = [];
afterEach(async () => {
  await Promise.all(servers.map((s) => s.close()));
  servers = [];
});

async function start(): Promise<FakeSalesforceServer> {
  const s = await startFakeSalesforce({ client: CLIENT });
  servers.push(s);
  return s;
}

const post = (s: FakeSalesforceServer, path: string, body: unknown) =>
  fetch(`${s.url}${path}`, { method: "POST", body: JSON.stringify(body) }).then(async (r) => {
    expect(r.status).toBe(200);
    return (await r.json()) as any;
  });

/** Pear's part of the sign-in, as its salesforce.com provider and helpers.OAuth2 do it. */
async function authorize(s: FakeSalesforceServer) {
  const verifier = randomBytes(32).toString("base64url");
  const url = new URL(`${s.url}/services/oauth2/authorize`);
  url.search = new URLSearchParams({
    client_id: CLIENT.clientId,
    response_type: "code",
    redirect_uri: REDIRECT,
    scope: "api refresh_token openid",
    state: "st",
    code_challenge_method: "S256",
    code_challenge: createHash("sha256").update(verifier).digest("base64url"),
  }).toString();
  return { verifier, res: await fetch(url, { redirect: "manual" }) };
}

const token = (s: FakeSalesforceServer, params: Record<string, string>) =>
  fetch(`${s.url}/services/oauth2/token`, {
    method: "POST",
    body: new URLSearchParams({
      client_id: CLIENT.clientId,
      client_secret: CLIENT.clientSecret,
      ...params,
    }),
  });

async function signIn(s: FakeSalesforceServer, email: string) {
  await post(s, "/admin/next-user", { email });
  const { verifier, res } = await authorize(s);
  expect(res.status).toBe(302);
  const back = new URL(res.headers.get("location")!);
  expect(back.origin + back.pathname).toBe(REDIRECT);
  expect(back.searchParams.get("state")).toBe("st");
  const params = {
    grant_type: "authorization_code",
    code: back.searchParams.get("code")!,
    redirect_uri: REDIRECT,
    code_verifier: verifier,
  };
  const answer = await token(s, params);
  expect(answer.status).toBe(200);
  // A code works once.
  expect((await token(s, params)).status).toBe(400);
  return (await answer.json()) as Record<string, string>;
}

const source =
  (s: FakeSalesforceServer, access: string): SourceFetch =>
  (path, init = {}) =>
    fetch(`${s.url}${path}`, {
      method: init.method,
      headers: { ...init.headers, authorization: `Bearer ${access}` },
      body: init.body,
    });

describe("fake Salesforce server", () => {
  it("signs two users in, and shows each their own fields and records", async () => {
    const s = await start();
    await post(s, "/admin/users", { name: "Alice", email: "alice@example.com" });
    await post(s, "/admin/users", {
      name: "Bob",
      email: "bob@example.com",
      hiddenFields: { Opportunity: ["Amount"] },
    });
    const { id: x } = await post(s, "/admin/records", {
      object: "Opportunity",
      fields: { Name: "X", Amount: 10.5 },
      readers: ["alice@example.com", "bob@example.com"],
    });
    const { id: y } = await post(s, "/admin/records", {
      object: "Opportunity",
      fields: { Name: "Y" },
      readers: ["alice@example.com"],
    });
    const see = async (email: string) => {
      const client = new SalesforceClient(source(s, (await signIn(s, email)).access_token!));
      const { Opportunity } = await client.describe(["Opportunity"]);
      const { fields } = (await viewOf(Opportunity as Describe))!;
      const [r] = await client.run([{ kind: "fetch", object: "Opportunity", fields, ids: [x, y] }]);
      return (r as { records: Record<string, unknown>[] }).records;
    };
    const alices = await see("alice@example.com");
    expect(alices).toMatchObject([{ Name: "X", Amount: 10.5 }, { Name: "Y" }]);
    const bobs = await see("bob@example.com");
    expect(bobs).toMatchObject([{ Name: "X" }]);
    expect(bobs[0]).not.toHaveProperty("Amount");

    await post(s, "/admin/share", { id: y, email: "bob@example.com" });
    await post(s, "/admin/share", { id: x, email: "bob@example.com", on: false });
    await post(s, "/admin/edit", { id: y, fields: { Name: "Y2" } });
    expect(await see("bob@example.com")).toMatchObject([{ Name: "Y2" }]);
  });

  it("holds several orgs, whose users and records have the same ids", async () => {
    const s = await start();
    const { id: org } = await post(s, "/admin/orgs", { name: "Other" });
    const mine = await post(s, "/admin/users", { name: "Alice", email: "alice@example.com" });
    const other = await post(s, "/admin/users", { org, name: "Bob", email: "bob@example.com" });
    expect(other.id).toBe(mine.id);
    const readers = ["bob@example.com"];
    const fields = { Name: "Theirs" };
    const { id } = await post(s, "/admin/records", { org, object: "Account", fields, readers });
    const bobs = await signIn(s, "bob@example.com");
    expect(bobs.id).toContain(`/id/${org}/`);
    const refreshed = await token(s, {
      grant_type: "refresh_token",
      refresh_token: bobs.refresh_token!,
    });
    const { access_token } = (await refreshed.json()) as Record<string, string>;
    expect(access_token).toBe(bobs.access_token);
    const read = async (access: string) => {
      const part = { kind: "fetch" as const, object: "Account", fields: ["Name"], ids: [id] };
      const [r] = await new SalesforceClient(source(s, access)).run([part]);
      return (r as { records: Record<string, unknown>[] }).records;
    };
    expect(await read(bobs.access_token!)).toMatchObject([{ Name: "Theirs" }]);
    expect(await read((await signIn(s, "alice@example.com")).access_token!)).toEqual([]);
  });

  it("answers as pear's provider needs it to", async () => {
    const s = await start();
    const { id } = await post(s, "/admin/users", { name: "Alice", email: "alice@example.com" });
    const signedIn = await signIn(s, "alice@example.com");
    const host = new URL(s.url).host;
    // The provider takes only https, and its own host.
    expect(signedIn).toMatchObject({
      token_type: "Bearer",
      instance_url: `https://${host}`,
      id: `https://${host}/id/${s.salesforce.org.id}/${id}`,
    });
    const userinfo = (access: string) =>
      fetch(`${s.url}/services/oauth2/userinfo`, {
        headers: { authorization: `Bearer ${access}` },
      });
    expect(await (await userinfo(signedIn.access_token!)).json()).toMatchObject({
      user_id: id,
      organization_id: s.salesforce.org.id,
      preferred_username: "alice@example.com",
      email: "alice@example.com",
      name: "Alice",
    });
    expect((await userinfo("nope")).status).toBe(403);
    const again = await token(s, {
      grant_type: "refresh_token",
      refresh_token: signedIn.refresh_token!,
    });
    const refreshed = (await again.json()) as Record<string, string>;
    expect(refreshed).toMatchObject({
      access_token: signedIn.access_token,
      instance_url: `https://${host}`,
    });
    expect(refreshed).not.toHaveProperty("refresh_token");
    expect(await fetch(`${s.url}/admin/app`).then((r) => r.json())).toEqual(CLIENT);
  });

  it("refuses a wrong secret, verifier or refresh token, and signs in nobody unasked", async () => {
    const s = await start();
    const refresh = { grant_type: "refresh_token", refresh_token: "x" };
    expect((await token(s, { ...refresh, client_secret: "nope" })).status).toBe(400);
    expect(await (await token(s, refresh)).json()).toMatchObject({ error: "invalid_grant" });
    await post(s, "/admin/users", { name: "Alice", email: "alice@example.com" });
    const { res } = await authorize(s);
    const code = new URL(res.headers.get("location")!).searchParams.get("code")!;
    const wrong = {
      grant_type: "authorization_code",
      code,
      redirect_uri: REDIRECT,
      code_verifier: "x",
    };
    expect((await token(s, wrong)).status).toBe(400);
    await post(s, "/admin/users", { name: "Bob", email: "bob@example.com" });
    expect((await authorize(s)).res.status).toBe(400);
  });
});

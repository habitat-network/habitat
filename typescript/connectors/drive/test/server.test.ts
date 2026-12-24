import { afterEach, describe, expect, it } from "vitest";

import { startFakeDrive, type FakeDriveServer } from "../src/testing/server.ts";

const CLIENT = { clientId: "c.apps.googleusercontent.com", clientSecret: "cs" };

let servers: FakeDriveServer[] = [];
afterEach(async () => {
  await Promise.all(servers.map((s) => s.close()));
  servers = [];
});

async function start(): Promise<FakeDriveServer> {
  const s = await startFakeDrive({ client: CLIENT });
  servers.push(s);
  return s;
}

const REDIRECT = "https://pear.example/oauth/credential-callback";

async function consent(s: FakeDriveServer): Promise<URL> {
  const auth = new URL(`${s.url}/o/oauth2/v2/auth`);
  auth.search = new URLSearchParams({
    client_id: CLIENT.clientId,
    redirect_uri: REDIRECT,
    response_type: "code",
    scope: "openid email",
    state: "st",
    access_type: "offline",
  }).toString();
  const res = await fetch(auth, { redirect: "manual" });
  expect(res.status).toBe(302);
  return new URL(res.headers.get("location")!);
}

const tokenRequest = (s: FakeDriveServer, form: Record<string, string>) =>
  fetch(`${s.url}/token`, {
    method: "POST",
    headers: { "content-type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({
      client_id: CLIENT.clientId,
      client_secret: CLIENT.clientSecret,
      ...form,
    }),
  });

describe("fake Drive server", () => {
  it("consents, trades the code once for a token and an ID token, and refreshes", async () => {
    const s = await start();
    const back = await consent(s);
    expect(back.origin + back.pathname).toBe(REDIRECT);
    expect(back.searchParams.get("state")).toBe("st");
    const code = back.searchParams.get("code")!;
    const res = await tokenRequest(s, {
      grant_type: "authorization_code",
      code,
      redirect_uri: REDIRECT,
    });
    expect(res.status).toBe(200);
    const tok = (await res.json()) as {
      access_token: string;
      refresh_token: string;
      id_token: string;
    };
    expect(tok.access_token).toBe(s.drive.token);
    const claims = JSON.parse(
      Buffer.from(tok.id_token.split(".")[1]!, "base64url").toString(),
    );
    expect(claims).toMatchObject({ email: s.drive.admin, hd: s.drive.domain });
    const again = await tokenRequest(s, {
      grant_type: "authorization_code",
      code,
      redirect_uri: REDIRECT,
    });
    expect(again.status).toBe(400);
    const refreshed = await tokenRequest(s, {
      grant_type: "refresh_token",
      refresh_token: tok.refresh_token,
    });
    expect(
      ((await refreshed.json()) as { access_token: string }).access_token,
    ).toBe(s.drive.token);
  });

  it("refuses a wrong client secret", async () => {
    const s = await start();
    const res = await tokenRequest(s, {
      client_secret: "nope",
      grant_type: "refresh_token",
      refresh_token: "x",
    });
    expect(res.status).toBe(401);
  });

  it("serves Drive for the token, and changes it through the admin API", async () => {
    const s = await start();
    const post = (path: string, body: unknown) =>
      fetch(`${s.url}${path}`, {
        method: "POST",
        body: JSON.stringify(body),
      }).then((r) => r.json() as Promise<any>);
    const { id } = await post("/admin/items", { name: "Plan" });
    await post("/admin/rename", { id, name: "Plan v2" });
    const auth = { authorization: `Bearer ${s.drive.token}` };
    const file = await fetch(`${s.url}/drive/v3/files/${id}?fields=*`, {
      headers: auth,
    }).then((r) => r.json() as Promise<any>);
    expect(file).toMatchObject({ id, name: "Plan v2" });
    expect((await fetch(`${s.url}/drive/v3/files/${id}`)).status).toBe(401);
    expect(
      await fetch(`${s.url}/admin/app`).then((r) => r.json()),
    ).toMatchObject(CLIENT);
  });
});

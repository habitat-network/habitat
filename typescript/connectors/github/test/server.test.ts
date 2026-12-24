import { createHmac, createPrivateKey, sign } from "node:crypto";
import { createServer } from "node:http";
import { afterEach, describe, expect, it } from "vitest";

import {
  startFakeGitHub,
  type FakeGitHubServer,
} from "../src/testing/server.ts";

const APP = {
  clientId: "Iv1.test",
  slug: "habitat-test",
  webhookSecret: "whsec",
};

function appJwt(privateKey: string, iss: string, expIn = 540): string {
  const b64 = (o: unknown) =>
    Buffer.from(JSON.stringify(o)).toString("base64url");
  const now = Math.floor(Date.now() / 1000);
  const input = `${b64({ alg: "RS256", typ: "JWT" })}.${b64({ iss, iat: now - 60, exp: now + expIn })}`;
  const sig = sign(
    "RSA-SHA256",
    Buffer.from(input),
    createPrivateKey(privateKey),
  ).toString("base64url");
  return `${input}.${sig}`;
}

let servers: { close(): Promise<void> }[] = [];
afterEach(async () => {
  await Promise.all(servers.map((s) => s.close()));
  servers = [];
});

async function start(setupUrl?: string): Promise<FakeGitHubServer> {
  const s = await startFakeGitHub({ app: { ...APP, setupUrl } });
  servers.push(s);
  return s;
}

describe("fake GitHub server", () => {
  it("installs the App: install page back to the Setup URL, then an installation token for the App JWT", async () => {
    const s = await start("https://pear.example/oauth/credential-callback");
    const install = await fetch(
      `${s.url}/apps/${APP.slug}/installations/new?state=st`,
      {
        redirect: "manual",
      },
    );
    expect(install.status).toBe(302);
    const back = new URL(install.headers.get("location")!);
    expect(back.origin + back.pathname).toBe(
      "https://pear.example/oauth/credential-callback",
    );
    expect(Object.fromEntries(back.searchParams)).toEqual({
      installation_id: "1",
      setup_action: "install",
      state: "st",
    });

    const { privateKey } = (await (
      await fetch(`${s.url}/admin/app`)
    ).json()) as { privateKey: string };
    const auth = {
      authorization: `Bearer ${appJwt(privateKey, APP.clientId)}`,
    };
    const inst = await fetch(`${s.url}/app/installations/1`, { headers: auth });
    expect(await inst.json()).toMatchObject({
      id: 1,
      account: { login: "acme", type: "Organization" },
    });
    const tok = await fetch(`${s.url}/app/installations/1/access_tokens`, {
      method: "POST",
      headers: auth,
    });
    expect(tok.status).toBe(201);
    const { token } = (await tok.json()) as { token: string };
    const repos = await fetch(`${s.url}/installation/repositories`, {
      headers: { authorization: `Bearer ${token}` },
    });
    expect(await repos.json()).toEqual({ total_count: 0, repositories: [] });

    // A JWT from another App, or an expired one, is refused.
    for (const jwt of [
      appJwt(privateKey, "Iv1.other"),
      appJwt(privateKey, APP.clientId, -10),
    ]) {
      const r = await fetch(`${s.url}/app/installations/1`, {
        headers: { authorization: `Bearer ${jwt}` },
      });
      expect(r.status).toBe(401);
    }
  });

  it("delivers the admin API's changes as signed webhooks", async () => {
    const got: { event: string; sig: string; body: string }[] = [];
    const hook = createServer(async (req, res) => {
      const chunks: Buffer[] = [];
      for await (const c of req) chunks.push(c as Buffer);
      got.push({
        event: String(req.headers["x-github-event"]),
        sig: String(req.headers["x-hub-signature-256"]),
        body: Buffer.concat(chunks).toString(),
      });
      res.end();
    });
    await new Promise<void>((r) => hook.listen(0, "127.0.0.1", r));
    servers.push({ close: () => new Promise((r) => hook.close(() => r())) });
    const addr = hook.address() as { port: number };

    const s = await start();
    await fetch(`${s.url}/admin/webhook-url`, {
      method: "PUT",
      body: JSON.stringify({ url: `http://127.0.0.1:${addr.port}/hook` }),
    });
    const post = (path: string, body: unknown) =>
      fetch(`${s.url}${path}`, {
        method: "POST",
        body: JSON.stringify(body),
      }).then((r) => r.json());
    const { id: user } = (await post("/admin/users", {
      login: "alice",
      member: "member",
    })) as { id: number };
    const { id: repo } = (await post("/admin/repos", { name: "core" })) as {
      id: number;
    };
    await post("/admin/issues", { repo, user, title: "hello" });
    expect(got.map((g) => g.event)).toEqual([
      "organization",
      "repository",
      "installation_repositories",
      "issues",
    ]);
    for (const g of got) {
      expect(g.sig).toBe(
        `sha256=${createHmac("sha256", APP.webhookSecret).update(g.body).digest("hex")}`,
      );
    }
  });
});

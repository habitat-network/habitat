// An HTTP fake Gong for test beds, OAuth and API on one host (pear's gong.io provider points
// everything at it):
// - the authorize page (/oauth2/authorize) redirects straight back to the client's redirect_uri with
//   a code, as if a tech admin approved the integration;
// - the token endpoint (/oauth2/generate-customer-token, HTTP Basic client auth) trades the code, or
//   the last refresh token, for new tokens, and names this host as the company's API;
// - the API (FakeGong), for those tokens;
// - an admin API that changes the company: POST /admin/{workspaces,users,profiles,calls,scorecards}
//   takes what FakeGong's add methods take and answers {id}; POST /admin/calls/private takes
//   {id, on}.
//
// It imports nothing at runtime but node: and FakeGong, so `node server-main.ts` runs it from a
// read-only mount.

import { randomUUID } from "node:crypto";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";

import { FakeGong } from "./fake-gong.ts";

export interface GongOAuthClient {
  clientId: string;
  clientSecret: string;
}

export interface FakeGongServer {
  url: string;
  gong: FakeGong;
  close(): Promise<void>;
}

async function readBody(req: IncomingMessage): Promise<string> {
  const chunks: Buffer[] = [];
  for await (const c of req) chunks.push(c as Buffer);
  return Buffer.concat(chunks).toString("utf8");
}

function json(res: ServerResponse, status: number, body: unknown) {
  res.writeHead(status, { "content-type": "application/json" });
  res.end(JSON.stringify(body));
}

export async function startFakeGong(opts: {
  port?: number;
  host?: string;
  client: GongOAuthClient;
}): Promise<FakeGongServer> {
  const gong = new FakeGong();
  /** Codes not traded yet: the redirect URI and scopes they were for. */
  const codes = new Map<string, { redirect: string; scope: string }>();
  /** The refresh tokens that work, with their scopes. */
  const refreshTokens = new Map<string, string>();

  function admin(path: string, b: any): unknown {
    switch (path) {
      case "/admin/workspaces":
        return { id: gong.addWorkspace(b) };
      case "/admin/users":
        return { id: gong.addUser(b) };
      case "/admin/profiles":
        return { id: gong.addProfile(b) };
      case "/admin/calls":
        return { id: gong.addCall(b) };
      case "/admin/scorecards":
        return { id: gong.addScorecard(b) };
      case "/admin/calls/private":
        gong.setPrivate(b.id, b.on);
        return {};
      default:
        return undefined;
    }
  }

  async function token(req: IncomingMessage, res: ServerResponse) {
    const { clientId, clientSecret } = opts.client;
    const basic = `Basic ${Buffer.from(`${clientId}:${clientSecret}`).toString("base64")}`;
    if (req.headers.authorization !== basic) return json(res, 401, { error: "invalid_client" });
    const form = new URLSearchParams(await readBody(req));
    let scope: string | undefined;
    if (form.get("grant_type") === "authorization_code") {
      const code = form.get("code") ?? "";
      const issued = codes.get(code);
      codes.delete(code);
      if (issued?.redirect === form.get("redirect_uri")) scope = issued.scope;
    } else if (form.get("grant_type") === "refresh_token") {
      const refresh = form.get("refresh_token") ?? "";
      scope = refreshTokens.get(refresh);
      refreshTokens.delete(refresh);
    } else {
      return json(res, 400, { error: "unsupported_grant_type" });
    }
    if (scope === undefined) return json(res, 400, { error: "invalid_grant" });
    const access = `at_${randomUUID()}`;
    const refresh = `rt_${randomUUID()}`;
    gong.tokens.add(access);
    refreshTokens.set(refresh, scope);
    return json(res, 200, {
      access_token: access,
      refresh_token: refresh,
      expires_in: 86400,
      token_type: "Bearer",
      scope,
      // The host pear reached this through, which is the only one it accepts besides Gong's own.
      api_base_url_for_customer: `https://${req.headers.host}`,
    });
  }

  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url ?? "/", "http://fake-gong");
      const path = url.pathname;
      if (req.method === "GET" && path === "/oauth2/authorize") {
        const q = url.searchParams;
        const redirect = q.get("redirect_uri");
        const known = q.get("client_id") === opts.client.clientId;
        if (!known || !redirect || q.get("response_type") !== "code") {
          return json(res, 400, { error: "invalid_request" });
        }
        const code = randomUUID();
        codes.set(code, { redirect, scope: q.get("scope") ?? "" });
        const back = new URL(redirect);
        back.searchParams.set("code", code);
        back.searchParams.set("state", q.get("state") ?? "");
        res.writeHead(302, { location: back.toString() });
        return res.end();
      }
      if (req.method === "POST" && path === "/oauth2/generate-customer-token") {
        return await token(req, res);
      }
      if (req.method === "POST" && path.startsWith("/admin/")) {
        const out = admin(path, JSON.parse((await readBody(req)) || "{}"));
        return out === undefined ? json(res, 404, { error: "not found" }) : json(res, 200, out);
      }
      const body = req.method === "GET" || req.method === "HEAD" ? undefined : await readBody(req);
      const out = await gong.handle(
        new Request(`https://us-12345.api.gong.io${path}${url.search}`, {
          method: req.method,
          headers: { authorization: req.headers.authorization ?? "" },
          body,
        }),
      );
      res.writeHead(out.status, Object.fromEntries(out.headers));
      res.end(await out.text());
    } catch (err) {
      json(res, 500, { error: String(err) });
    }
  });
  const host = opts.host ?? "127.0.0.1";
  await new Promise<void>((resolve) => server.listen(opts.port ?? 0, host, resolve));
  const addr = server.address();
  const port = typeof addr === "object" && addr ? addr.port : opts.port;
  return {
    url: `http://${host}:${port}`,
    gong,
    close: () => new Promise((resolve) => server.close(() => resolve())),
  };
}

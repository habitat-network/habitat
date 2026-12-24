// An HTTP fake Notion for test beds, OAuth and API on one host (pear's
// notion.com provider points everything at it with notion_host):
// - the authorize page (/v1/oauth/authorize) redirects straight back to the
//   client's redirect_uri with a code, as if the user picked their pages and
//   allowed access. Who signs in is the "next user" an admin set (POST
//   /admin/next-user), or the only user when there is one;
// - the token endpoint (/v1/oauth/token, HTTP Basic client auth, JSON body)
//   trades the code, or a refresh token, for that user's token, and names
//   the user as the bot's owner;
// - the API (FakeNotion), for each user's token;
// - an admin API that changes the workspace. GET /admin/app returns what an
//   admin copies from Notion's integration settings: the client's ID and
//   secret.
//
// It imports nothing at runtime but node: and FakeNotion, so
// `node server-main.ts` runs it from a read-only mount.

import { randomUUID } from "node:crypto";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";

import { FakeNotion, WORKSPACE_ID, WORKSPACE_NAME, type FakeUser } from "./fake-notion.ts";

export interface NotionOAuthClient {
  clientId: string;
  clientSecret: string;
}

export interface FakeNotionServer {
  url: string;
  notion: FakeNotion;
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

const refreshTokenFor = (u: FakeUser) => `nrt_${u.id.replace(/-/g, "")}`;

export async function startFakeNotion(opts: {
  port?: number;
  host?: string;
  client: NotionOAuthClient;
}): Promise<FakeNotionServer> {
  const notion = new FakeNotion();
  /** Codes handed out at authorize: the redirect URI they were for, and who signed in. */
  const codes = new Map<string, { redirect: string; user: string }>();
  /** Who signs in at the next authorize, by email. */
  let nextUser: string | undefined;

  function admin(path: string, b: Record<string, any>): unknown {
    switch (path) {
      case "/admin/users":
        return { id: notion.addUser({ name: b.name ?? b.email, email: b.email }) };
      case "/admin/pages":
        return { id: notion.addPage({ title: b.title, parentId: b.parentId, text: b.text }) };
      case "/admin/share":
        notion.share(b.email, b.pageId);
        return {};
      case "/admin/unshare":
        notion.unshare(b.email, b.pageId);
        return {};
      case "/admin/edit":
        notion.edit(b.pageId, { title: b.title, text: b.text });
        return {};
      case "/admin/trash":
        notion.trash(b.pageId);
        return {};
      case "/admin/next-user":
        if (!notion.userByEmail(b.email)) throw new Error(`no user ${b.email}`);
        nextUser = String(b.email).toLowerCase();
        return {};
      default:
        return undefined;
    }
  }

  /** Who signs in now: the next user an admin set, else the only user. */
  function signingIn(): FakeUser | undefined {
    if (nextUser) return notion.userByEmail(nextUser);
    const all = [...notion.users.values()];
    return all.length === 1 ? all[0] : undefined;
  }

  function tokenAnswer(u: FakeUser) {
    return {
      access_token: notion.tokenFor(u.email),
      refresh_token: refreshTokenFor(u),
      token_type: "bearer",
      bot_id: u.botId,
      workspace_id: WORKSPACE_ID,
      workspace_name: WORKSPACE_NAME,
      workspace_icon: null,
      owner: { type: "user", user: notion.userObject(u) },
      duplicated_template_id: null,
      request_id: randomUUID(),
    };
  }

  async function token(req: IncomingMessage, res: ServerResponse) {
    const basic = `Basic ${Buffer.from(`${opts.client.clientId}:${opts.client.clientSecret}`).toString("base64")}`;
    if (req.headers.authorization !== basic) {
      return json(res, 401, { error: "invalid_client", error_description: "Invalid client." });
    }
    let b: Record<string, unknown>;
    try {
      b = JSON.parse(await readBody(req)) as Record<string, unknown>;
    } catch {
      return json(res, 400, { error: "invalid_request", error_description: "Body must be JSON." });
    }
    if (b.grant_type === "authorization_code") {
      const code = typeof b.code === "string" ? b.code : "";
      const issued = codes.get(code);
      codes.delete(code);
      const u = issued && notion.users.get(issued.user);
      if (!issued || !u || issued.redirect !== b.redirect_uri) {
        return json(res, 400, { error: "invalid_grant", error_description: "Invalid code." });
      }
      return json(res, 200, tokenAnswer(u));
    }
    if (b.grant_type === "refresh_token") {
      const u = [...notion.users.values()].find((x) => refreshTokenFor(x) === b.refresh_token);
      if (!u) return json(res, 400, { error: "invalid_grant", error_description: "Invalid refresh token." });
      return json(res, 200, tokenAnswer(u));
    }
    return json(res, 400, { error: "unsupported_grant_type", error_description: "Unsupported grant type." });
  }

  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url ?? "/", "http://fake-notion");
      const path = url.pathname;
      if (req.method === "GET" && path === "/v1/oauth/authorize") {
        const q = url.searchParams;
        const redirect = q.get("redirect_uri");
        if (q.get("client_id") !== opts.client.clientId || !redirect || q.get("response_type") !== "code") {
          return json(res, 400, { error: "invalid_request" });
        }
        const u = signingIn();
        if (!u) return json(res, 400, { error: "no_user", error_description: "No next user is set." });
        const back = new URL(redirect);
        const code = randomUUID();
        codes.set(code, { redirect, user: u.id });
        back.searchParams.set("code", code);
        back.searchParams.set("state", q.get("state") ?? "");
        res.writeHead(302, { location: back.toString() });
        return res.end();
      }
      if (req.method === "POST" && path === "/v1/oauth/token") return await token(req, res);
      if (req.method === "GET" && path === "/admin/app") {
        return json(res, 200, { ...opts.client, workspaceId: WORKSPACE_ID, workspaceName: WORKSPACE_NAME });
      }
      if (req.method === "POST" && path.startsWith("/admin/")) {
        const out = admin(path, JSON.parse((await readBody(req)) || "{}"));
        if (out === undefined) return json(res, 404, { error: "not found" });
        return json(res, 200, out);
      }
      const body = req.method === "GET" || req.method === "HEAD" ? undefined : await readBody(req);
      const out = await notion.handle(
        new Request(`https://api.notion.com${path}${url.search}`, {
          method: req.method,
          headers: req.headers as Record<string, string>,
          body,
        }),
      );
      res.writeHead(out.status, Object.fromEntries(out.headers));
      res.end(await out.text());
    } catch (err) {
      json(res, 500, { error: String(err) });
    }
  });
  await new Promise<void>((resolve) => server.listen(opts.port ?? 0, opts.host ?? "127.0.0.1", resolve));
  const addr = server.address();
  const port = typeof addr === "object" && addr ? addr.port : opts.port;
  return {
    url: `http://${opts.host ?? "127.0.0.1"}:${port}`,
    notion,
    close: () => new Promise((resolve) => server.close(() => resolve())),
  };
}

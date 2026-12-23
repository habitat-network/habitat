// An HTTP fake Salesforce for test beds, sign-in and API on one host, which
// pear's salesforce.com provider accepts as both login host and instance:
// - the authorize page (/services/oauth2/authorize) redirects straight back
//   to the client's redirect_uri with a code, as if the user allowed access.
//   Who signs in is the "next user" an admin set (POST /admin/next-user), or
//   the only user when there is one;
// - the token endpoint (/services/oauth2/token, a form with the client's ID
//   and secret) trades the code and its PKCE verifier, or a refresh token, for
//   that user's token. It names the instance by the host the request was sent
//   to, over https: pear takes no other, so a bed puts TLS in front;
// - userinfo and the API (FakeSalesforce), for each user's token;
// - an admin API that changes the org. GET /admin/app returns what an admin
//   copies from the external client app: the client's ID and secret.
//
// It imports nothing at runtime but node: and FakeSalesforce, so
// `node server-main.ts` runs it from a read-only mount.

import { createHash, randomUUID } from "node:crypto";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";

import { FakeSalesforce, type FakeUser } from "./fake-salesforce.ts";

export interface SalesforceOAuthClient {
  clientId: string;
  clientSecret: string;
}

export interface FakeSalesforceServer {
  url: string;
  salesforce: FakeSalesforce;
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

const refreshTokenFor = (u: FakeUser) => `5Aep${u.id}`;

export async function startFakeSalesforce(opts: {
  port?: number;
  host?: string;
  client: SalesforceOAuthClient;
}): Promise<FakeSalesforceServer> {
  const salesforce = new FakeSalesforce({ now: Date.now });
  /** Codes handed out at authorize, and what trading them takes. */
  const codes = new Map<string, { redirect: string; challenge: string; user: FakeUser }>();
  /** Who signs in at the next authorize, by email. */
  let nextUser: string | undefined;

  function admin(path: string, b: Record<string, any>): unknown {
    switch (path) {
      case "/admin/users": {
        const id = salesforce.addUser({ name: b.name ?? b.email, email: b.email });
        const hidden = (b.hiddenFields ?? {}) as Record<string, string[]>;
        for (const [object, fields] of Object.entries(hidden)) {
          for (const field of fields) salesforce.hideField(object, field, id);
        }
        return { id };
      }
      case "/admin/records": {
        const id = salesforce.addRecord(b.object, b.fields);
        for (const reader of (b.readers ?? []) as string[]) salesforce.share(id, reader);
        return { id };
      }
      case "/admin/share":
        salesforce.share(b.id, b.email, b.on ?? true);
        return {};
      case "/admin/edit":
        salesforce.edit(b.id, b.fields);
        return {};
      case "/admin/next-user":
        if (!salesforce.userByEmail(b.email)) throw new Error(`no user ${b.email}`);
        nextUser = b.email;
        return {};
      default:
        return undefined;
    }
  }

  /** Who signs in now: the next user an admin set, else the only user. */
  function signingIn(): FakeUser | undefined {
    if (nextUser) return salesforce.userByEmail(nextUser);
    const all = [...salesforce.users.values()];
    return all.length === 1 ? all[0] : undefined;
  }

  async function token(req: IncomingMessage, res: ServerResponse) {
    const refuse = (error: string, error_description: string) =>
      json(res, 400, { error, error_description });
    const form = new URLSearchParams(await readBody(req));
    if (
      form.get("client_id") !== opts.client.clientId ||
      form.get("client_secret") !== opts.client.clientSecret
    ) {
      return refuse("invalid_client", "invalid client credentials");
    }
    const host = `https://${req.headers.host}`;
    const answer = (u: FakeUser) => ({
      access_token: salesforce.tokenFor(u.id),
      signature: "fake",
      scope: "refresh_token openid api",
      instance_url: host,
      id: `${host}/id/${salesforce.org.id}/${u.id}`,
      token_type: "Bearer",
      issued_at: String(Date.now()),
    });
    switch (form.get("grant_type")) {
      case "authorization_code": {
        const code = form.get("code") ?? "";
        const issued = codes.get(code);
        codes.delete(code);
        const challenge = createHash("sha256")
          .update(form.get("code_verifier") ?? "")
          .digest("base64url");
        if (
          !issued ||
          issued.redirect !== form.get("redirect_uri") ||
          issued.challenge !== challenge
        ) {
          return refuse("invalid_grant", "invalid authorization code");
        }
        return json(res, 200, {
          ...answer(issued.user),
          refresh_token: refreshTokenFor(issued.user),
        });
      }
      case "refresh_token": {
        const all = [...salesforce.users.values()];
        const u = all.find((x) => refreshTokenFor(x) === form.get("refresh_token"));
        // As Salesforce does, without another refresh token.
        if (!u) return refuse("invalid_grant", "expired access/refresh token");
        return json(res, 200, answer(u));
      }
      default:
        return refuse("unsupported_grant_type", "grant type not supported");
    }
  }

  function authorize(q: URLSearchParams, res: ServerResponse) {
    const redirect = q.get("redirect_uri");
    const challenge = q.get("code_challenge");
    if (
      q.get("client_id") !== opts.client.clientId ||
      q.get("response_type") !== "code" ||
      q.get("code_challenge_method") !== "S256" ||
      !challenge ||
      !redirect
    ) {
      return json(res, 400, { error: "invalid_request" });
    }
    const user = signingIn();
    if (!user) {
      return json(res, 400, { error: "no_user", error_description: "No next user is set." });
    }
    const code = randomUUID();
    codes.set(code, { redirect, challenge, user });
    const back = new URL(redirect);
    back.searchParams.set("code", code);
    back.searchParams.set("state", q.get("state") ?? "");
    res.writeHead(302, { location: back.toString() });
    res.end();
  }

  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url ?? "/", "http://fake-salesforce");
      const path = url.pathname;
      if (req.method === "GET" && path === "/services/oauth2/authorize") {
        return authorize(url.searchParams, res);
      }
      if (req.method === "POST" && path === "/services/oauth2/token") return await token(req, res);
      if (req.method === "GET" && path === "/admin/app") return json(res, 200, opts.client);
      if (req.method === "POST" && path.startsWith("/admin/")) {
        const out = admin(path, JSON.parse((await readBody(req)) || "{}"));
        return out === undefined ? json(res, 404, { error: "not found" }) : json(res, 200, out);
      }
      const body = req.method === "GET" || req.method === "HEAD" ? undefined : await readBody(req);
      const out = await salesforce.handle(
        new Request(`https://fake.my.salesforce.com${path}${url.search}`, {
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
  await new Promise<void>((resolve) =>
    server.listen(opts.port ?? 0, opts.host ?? "127.0.0.1", resolve),
  );
  const addr = server.address();
  const port = typeof addr === "object" && addr ? addr.port : opts.port;
  return {
    url: `http://${opts.host ?? "127.0.0.1"}:${port}`,
    salesforce,
    close: () => new Promise((resolve) => server.close(() => resolve())),
  };
}

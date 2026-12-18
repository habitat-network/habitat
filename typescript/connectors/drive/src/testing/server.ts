// An HTTP fake Google for test beds, OAuth and APIs on one host (pear's
// drive.google.com provider points everything at it with drive_host):
// - the consent page (/o/oauth2/v2/auth) redirects straight back to the
//   client's redirect_uri with a code, as if the admin consented;
// - the token endpoint (/token) trades the code, or a refresh token, for
//   the Drive token, checking the client's ID and secret, and returns an
//   ID token naming the admin;
// - userinfo (/v1/userinfo) names the admin, for that token;
// - Drive and the Directory API (FakeDrive), for that token;
// - an admin API that changes the domain. GET /admin/app returns what an
//   admin copies from the Google Cloud console: the client's ID and secret.
//
// It imports nothing at runtime but node: and FakeDrive, so
// `node server-main.ts` runs it from a read-only mount.

import { randomUUID } from "node:crypto";
import {
  createServer,
  type IncomingMessage,
  type ServerResponse,
} from "node:http";

import { FakeDrive, type Grantee } from "./fake-drive.ts";

export interface GoogleClient {
  clientId: string;
  clientSecret: string;
}

export interface FakeDriveServer {
  url: string;
  drive: FakeDrive;
  close(): Promise<void>;
}

const REFRESH_TOKEN = "1//fake-refresh-token";

async function readBody(req: IncomingMessage): Promise<string> {
  const chunks: Buffer[] = [];
  for await (const c of req) chunks.push(c as Buffer);
  return Buffer.concat(chunks).toString("utf8");
}

function json(res: ServerResponse, status: number, body: unknown) {
  res.writeHead(status, { "content-type": "application/json" });
  res.end(JSON.stringify(body));
}

/** An unsigned ID token: pear reads it from the token endpoint over TLS and does not check its signature. */
function idToken(email: string, domain: string): string {
  const b64 = (o: unknown) =>
    Buffer.from(JSON.stringify(o)).toString("base64url");
  return `${b64({ alg: "RS256", typ: "JWT" })}.${b64({ email, hd: domain, sub: "1000001", email_verified: true })}.sig`;
}

export async function startFakeDrive(opts: {
  port?: number;
  host?: string;
  client: GoogleClient;
}): Promise<FakeDriveServer> {
  const drive = new FakeDrive();
  /** Codes handed out at consent, with the redirect URI they were for. */
  const codes = new Map<string, string>();

  function admin(path: string, b: Record<string, any>): unknown {
    switch (path) {
      case "/admin/users":
        return { email: drive.addUser(b.local) };
      case "/admin/groups":
        return {
          email: drive.addGroup(b as Parameters<FakeDrive["addGroup"]>[0]),
        };
      case "/admin/group-members":
        drive.setGroupMember(b.group, b.member, b.on !== false);
        return {};
      case "/admin/shared-drives":
        return {
          id: drive.addSharedDrive(
            b as Parameters<FakeDrive["addSharedDrive"]>[0],
          ),
        };
      case "/admin/items":
        return { id: drive.addItem(b as Parameters<FakeDrive["addItem"]>[0]) };
      case "/admin/shares":
        drive.share(b.id, b.grantee as Grantee, b.on !== false);
        return {};
      case "/admin/rename":
        drive.rename(b.id, b.name);
        return {};
      case "/admin/trash":
        drive.trash(b.id);
        return {};
      default:
        return undefined;
    }
  }

  async function token(req: IncomingMessage, res: ServerResponse) {
    const form = new URLSearchParams(await readBody(req));
    if (
      form.get("client_id") !== opts.client.clientId ||
      form.get("client_secret") !== opts.client.clientSecret
    ) {
      return json(res, 401, {
        error: "invalid_client",
        error_description: "The OAuth client was not found.",
      });
    }
    const grant = form.get("grant_type");
    if (grant === "authorization_code") {
      const code = form.get("code") ?? "";
      const redirect = codes.get(code);
      codes.delete(code);
      if (!redirect || redirect !== form.get("redirect_uri")) {
        return json(res, 400, {
          error: "invalid_grant",
          error_description: "Bad Request",
        });
      }
      return json(res, 200, {
        access_token: drive.token,
        expires_in: 3599,
        refresh_token: REFRESH_TOKEN,
        scope: "openid email",
        token_type: "Bearer",
        id_token: idToken(drive.admin, drive.domain),
      });
    }
    if (
      grant === "refresh_token" &&
      form.get("refresh_token") === REFRESH_TOKEN
    ) {
      return json(res, 200, {
        access_token: drive.token,
        expires_in: 3599,
        token_type: "Bearer",
      });
    }
    return json(res, 400, {
      error: "invalid_grant",
      error_description: "Bad Request",
    });
  }

  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url ?? "/", "http://fake-drive");
      const path = url.pathname;
      if (req.method === "GET" && path === "/o/oauth2/v2/auth") {
        const q = url.searchParams;
        const redirect = q.get("redirect_uri");
        if (q.get("client_id") !== opts.client.clientId || !redirect) {
          return json(res, 400, { error: "invalid_request" });
        }
        const back = new URL(redirect);
        const code = `4/${randomUUID()}`;
        codes.set(code, redirect);
        back.searchParams.set("code", code);
        back.searchParams.set("scope", q.get("scope") ?? "");
        back.searchParams.set("state", q.get("state") ?? "");
        res.writeHead(302, { location: back.toString() });
        return res.end();
      }
      if (req.method === "POST" && path === "/token")
        return await token(req, res);
      // OpenID Connect userinfo, which pear reads to name the account.
      if (req.method === "GET" && path === "/v1/userinfo") {
        if (req.headers.authorization !== `Bearer ${drive.token}`) {
          return json(res, 401, { error: "invalid_token" });
        }
        return json(res, 200, {
          sub: drive.admin,
          email: drive.admin,
          email_verified: true,
        });
      }
      if (req.method === "GET" && path === "/admin/app") {
        return json(res, 200, {
          ...opts.client,
          admin: drive.admin,
          domain: drive.domain,
        });
      }
      if (req.method === "POST" && path.startsWith("/admin/")) {
        const out = admin(path, JSON.parse(await readBody(req)));
        if (out === undefined) return json(res, 404, { error: "not found" });
        return json(res, 200, out);
      }
      const out = await drive.handle(
        new Request(`https://www.googleapis.com${path}${url.search}`, {
          method: req.method,
          headers: req.headers as Record<string, string>,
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
    drive,
    close: () => new Promise((resolve) => server.close(() => resolve())),
  };
}

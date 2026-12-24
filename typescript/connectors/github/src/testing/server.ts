// An HTTP fake GitHub for test beds, web and API on one host:
// - the App's install page (/apps/<slug>/installations/new) redirects
//   straight to the App's Setup URL with installation_id and
//   setup_action=install, as if the admin installed it;
// - the App API pear's github.com provider calls (/app/installations/...),
//   authenticated by an RS256 App JWT signed with the App's private key;
// - the REST API (FakeGitHub), for the installation token;
// - an admin API that changes the account and delivers the resulting
//   webhooks, signed with the App's webhook secret, to the URL set with
//   PUT /admin/webhook-url. GET /admin/app returns what an admin copies from
//   the App's settings page: its client ID, slug, private key and webhook
//   secret.
//
// It imports nothing at runtime but node: and FakeGitHub, so
// `node server-main.ts` runs it from a read-only mount.

import {
  createHmac,
  createPublicKey,
  createPrivateKey,
  generateKeyPairSync,
  randomUUID,
  verify,
} from "node:crypto";
import {
  createServer,
  type IncomingMessage,
  type ServerResponse,
} from "node:http";

import { FakeGitHub } from "./fake-github.ts";

export interface GitHubApp {
  clientId: string;
  slug: string;
  webhookSecret: string;
  /** Where the install page returns: pear's credential callback. */
  setupUrl?: string;
  /** The App's private key (PKCS#1 PEM); generated when absent. */
  privateKey?: string;
}

export interface FakeGitHubServer {
  url: string;
  github: FakeGitHub;
  /** The App's private key, PKCS#1 PEM, as GitHub hands it out. */
  privateKey: string;
  close(): Promise<void>;
}

const INSTALLATION_ID = 1;

async function readBody(req: IncomingMessage): Promise<string> {
  const chunks: Buffer[] = [];
  for await (const c of req) chunks.push(c as Buffer);
  return Buffer.concat(chunks).toString("utf8");
}

function json(res: ServerResponse, status: number, body: unknown) {
  res.writeHead(status, { "content-type": "application/json" });
  res.end(JSON.stringify(body));
}

/** Whether `auth` is "Bearer <App JWT>", RS256, issued by the App, unexpired. */
function validAppJwt(
  auth: string | undefined,
  publicKey: ReturnType<typeof createPublicKey>,
  clientId: string,
): boolean {
  const token = auth?.startsWith("Bearer ") ? auth.slice(7) : "";
  const [h, p, s] = token.split(".");
  if (!h || !p || !s) return false;
  try {
    const header = JSON.parse(Buffer.from(h, "base64url").toString()) as {
      alg?: string;
    };
    const claims = JSON.parse(Buffer.from(p, "base64url").toString()) as {
      iss?: unknown;
      exp?: number;
    };
    if (header.alg !== "RS256" || String(claims.iss) !== clientId) return false;
    if (!claims.exp || claims.exp * 1000 < Date.now()) return false;
    return verify(
      "RSA-SHA256",
      Buffer.from(`${h}.${p}`),
      publicKey,
      Buffer.from(s, "base64url"),
    );
  } catch {
    return false;
  }
}

export async function startFakeGitHub(opts: {
  port?: number;
  host?: string;
  app: GitHubApp;
}): Promise<FakeGitHubServer> {
  const github = new FakeGitHub();
  const privateKey = opts.app.privateKey
    ? createPrivateKey(opts.app.privateKey)
    : generateKeyPairSync("rsa", { modulusLength: 2048 }).privateKey;
  const publicKey = createPublicKey(privateKey);
  const privatePem = privateKey
    .export({ type: "pkcs1", format: "pem" })
    .toString();
  let setupUrl = opts.app.setupUrl;
  let webhookUrl: string | undefined;

  // Delivers queued webhooks in order; a failed delivery is reported to the
  // admin call that caused it.
  async function deliver(): Promise<void> {
    for (const d of github.takeDeliveries()) {
      if (!webhookUrl) continue;
      const body = JSON.stringify(d.payload);
      const sig = createHmac("sha256", opts.app.webhookSecret)
        .update(body)
        .digest("hex");
      const res = await fetch(webhookUrl, {
        method: "POST",
        headers: {
          "content-type": "application/json",
          "x-github-event": d.event,
          "x-github-delivery": randomUUID(),
          "x-hub-signature-256": `sha256=${sig}`,
        },
        body,
      });
      if (!res.ok)
        throw new Error(`webhook delivery: ${res.status} ${await res.text()}`);
    }
  }

  async function admin(path: string, b: Record<string, any>): Promise<unknown> {
    switch (path) {
      case "/admin/users":
        return {
          id: github.addUser(b as Parameters<FakeGitHub["addUser"]>[0]),
        };
      case "/admin/repos":
        return {
          id: github.addRepo(b as Parameters<FakeGitHub["addRepo"]>[0]),
        };
      case "/admin/issues":
        return { number: github.open(b.repo, b.user, b.title, !!b.pull) };
      case "/admin/comments":
        return { id: github.comment(b.repo, b.number, b.user, b.body) };
      case "/admin/collaborators":
        github.setCollaborator(b.repo, b.user, b.on !== false);
        return {};
      case "/admin/teams":
        return {
          id: github.addTeam(b as Parameters<FakeGitHub["addTeam"]>[0]),
        };
      case "/admin/team-members":
        github.setTeamMember(b.team, b.user, b.on !== false);
        return {};
      default:
        return undefined;
    }
  }

  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url ?? "/", "http://fake-github");
      const path = url.pathname;
      if (
        req.method === "GET" &&
        path === `/apps/${opts.app.slug}/installations/new`
      ) {
        if (!setupUrl)
          return json(res, 400, { message: "the App has no Setup URL" });
        const back = new URL(setupUrl);
        back.searchParams.set("installation_id", String(INSTALLATION_ID));
        back.searchParams.set("setup_action", "install");
        back.searchParams.set("state", url.searchParams.get("state") ?? "");
        res.writeHead(302, { location: back.toString() });
        return res.end();
      }
      if (path.startsWith("/app/")) {
        if (
          !validAppJwt(req.headers.authorization, publicKey, opts.app.clientId)
        ) {
          return json(res, 401, {
            message: "A JSON web token could not be decoded",
          });
        }
        if (
          req.method === "GET" &&
          path === `/app/installations/${INSTALLATION_ID}`
        ) {
          const a = github.account;
          return json(res, 200, {
            id: INSTALLATION_ID,
            account: { id: a.id, login: a.login, type: a.type },
          });
        }
        if (
          req.method === "POST" &&
          path === `/app/installations/${INSTALLATION_ID}/access_tokens`
        ) {
          return json(res, 201, {
            token: github.token,
            expires_at: new Date(Date.now() + 3600_000)
              .toISOString()
              .replace(/\.\d+Z$/, "Z"),
          });
        }
        return json(res, 404, { message: "Not Found" });
      }
      if (req.method === "GET" && path === "/admin/app") {
        return json(res, 200, {
          ...opts.app,
          setupUrl,
          privateKey: privatePem,
        });
      }
      if (
        req.method === "PUT" &&
        (path === "/admin/webhook-url" || path === "/admin/setup-url")
      ) {
        const u = JSON.parse(await readBody(req)).url as string;
        if (path === "/admin/webhook-url") webhookUrl = u;
        else setupUrl = u;
        return json(res, 200, {});
      }
      if (req.method === "POST" && path.startsWith("/admin/")) {
        const out = await admin(path, JSON.parse(await readBody(req)));
        if (out === undefined) return json(res, 404, { message: "Not Found" });
        await deliver();
        return json(res, 200, out);
      }
      const out = await github.handle(
        new Request(`https://api.github.com${path}${url.search}`, {
          method: req.method,
          headers: req.headers as Record<string, string>,
        }),
      );
      res.writeHead(out.status, Object.fromEntries(out.headers));
      res.end(await out.text());
    } catch (err) {
      json(res, 500, { message: String(err) });
    }
  });
  await new Promise<void>((resolve) =>
    server.listen(opts.port ?? 0, opts.host ?? "127.0.0.1", resolve),
  );
  const addr = server.address();
  const port = typeof addr === "object" && addr ? addr.port : opts.port;
  return {
    url: `http://${opts.host ?? "127.0.0.1"}:${port}`,
    github,
    privateKey: privatePem,
    close: () => new Promise((resolve) => server.close(() => resolve())),
  };
}

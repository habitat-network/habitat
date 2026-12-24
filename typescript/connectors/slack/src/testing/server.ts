// An HTTP fake Slack for test beds: the Web API (FakeSlack), the OAuth v2
// install pages (authorize redirects straight back with a code, as if the
// admin approved), and an admin API that changes the workspace and delivers
// the resulting Events API requests, signed with the app's signing secret,
// to the Request URL set with PUT /admin/events-url.
//
// It imports nothing at runtime but node:, so `node server-main.ts` runs it
// from a read-only mount.

import { createHmac, randomUUID } from "node:crypto";
import {
  createServer,
  type IncomingMessage,
  type ServerResponse,
} from "node:http";

import { FakeSlack } from "./fake-slack.ts";

export interface SlackApp {
  clientId: string;
  clientSecret: string;
  signingSecret: string;
}

export interface FakeSlackServer {
  url: string;
  slack: FakeSlack;
  close(): Promise<void>;
}

function signature(secret: string, ts: string, body: string): string {
  return (
    "v0=" +
    createHmac("sha256", secret).update(`v0:${ts}:${body}`).digest("hex")
  );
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

export async function startFakeSlack(opts: {
  port?: number;
  host?: string;
  app: SlackApp;
}): Promise<FakeSlackServer> {
  const slack = new FakeSlack();
  const codes = new Set<string>();
  let eventsUrl: string | undefined;

  // Delivers queued events in order; a failed delivery is reported to the
  // admin call that caused it.
  async function deliver(): Promise<void> {
    for (const event of slack.takeEvents()) {
      if (!eventsUrl) continue;
      const body = JSON.stringify({ ...event, api_app_id: opts.app.clientId });
      const ts = String(Math.floor(Date.now() / 1000));
      const res = await fetch(eventsUrl, {
        method: "POST",
        headers: {
          "content-type": "application/json",
          "x-slack-request-timestamp": ts,
          "x-slack-signature": signature(opts.app.signingSecret, ts, body),
        },
        body,
      });
      if (!res.ok)
        throw new Error(`event delivery: ${res.status} ${await res.text()}`);
    }
  }

  async function admin(
    path: string,
    body: Record<string, any>,
  ): Promise<unknown> {
    switch (path) {
      case "/admin/users":
        return slack.addUser(body as Parameters<FakeSlack["addUser"]>[0]);
      case "/admin/channels":
        return {
          id: slack.addChannel(body as Parameters<FakeSlack["addChannel"]>[0]),
        };
      case "/admin/messages":
        return {
          ts: slack.post(
            body.channel,
            body.user,
            body.text,
            body.thread_ts ? { thread_ts: body.thread_ts } : undefined,
          ),
        };
      case "/admin/join":
        slack.join(body.channel, body.user);
        return {};
      case "/admin/leave":
        slack.leave(body.channel, body.user);
        return {};
      default:
        return undefined;
    }
  }

  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url ?? "/", "http://fake-slack");
      if (req.method === "GET" && url.pathname === "/oauth/v2/authorize") {
        const redirect = url.searchParams.get("redirect_uri");
        if (
          url.searchParams.get("client_id") !== opts.app.clientId ||
          !redirect
        ) {
          return json(res, 400, { error: "invalid_client_id" });
        }
        const code = randomUUID();
        codes.add(code);
        const back = new URL(redirect);
        back.searchParams.set("code", code);
        back.searchParams.set("state", url.searchParams.get("state") ?? "");
        res.writeHead(302, { location: back.toString() });
        return res.end();
      }
      if (req.method === "POST" && url.pathname === "/api/oauth.v2.access") {
        const form = new URLSearchParams(await readBody(req));
        const code = form.get("code") ?? "";
        if (
          form.get("client_id") !== opts.app.clientId ||
          form.get("client_secret") !== opts.app.clientSecret ||
          !codes.delete(code)
        ) {
          return json(res, 200, { ok: false, error: "invalid_code" });
        }
        return json(res, 200, {
          ok: true,
          access_token: slack.token,
          token_type: "bot",
          scope:
            "channels:read,channels:history,groups:read,groups:history,users:read,users:read.email",
          bot_user_id: slack.botUserId,
          app_id: "AFAKE",
          team: { id: slack.teamId, name: "Fake Workspace" },
        });
      }
      if (url.pathname.startsWith("/api/")) {
        const body = req.method === "POST" ? await readBody(req) : undefined;
        const out = await slack.handle(
          new Request(`https://slack.com${url.pathname}${url.search}`, {
            method: req.method,
            headers: req.headers as Record<string, string>,
            body,
          }),
        );
        res.writeHead(out.status, Object.fromEntries(out.headers));
        return res.end(await out.text());
      }
      if (req.method === "PUT" && url.pathname === "/admin/events-url") {
        eventsUrl = JSON.parse(await readBody(req)).url;
        return json(res, 200, {});
      }
      if (req.method === "POST" && url.pathname.startsWith("/admin/")) {
        const out = await admin(url.pathname, JSON.parse(await readBody(req)));
        if (out === undefined) return json(res, 404, { error: "not found" });
        await deliver();
        return json(res, 200, out);
      }
      json(res, 404, { error: "not found" });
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
    slack,
    close: () => new Promise((resolve) => server.close(() => resolve())),
  };
}

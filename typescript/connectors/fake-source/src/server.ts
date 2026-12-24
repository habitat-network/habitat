import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { Store, type Delivery, type Workspace } from "./store.ts";

export { Store } from "./store.ts";
export type { Delivery } from "./store.ts";

export interface FakeSource {
  url: string;
  close(): Promise<void>;
  store: Store;
  /** Resolve once at least n webhook delivery attempts (total, all workspaces) have finished. */
  waitForDeliveries(n: number, timeoutMs?: number): Promise<Delivery[]>;
}

class HttpError extends Error {
  status: number;
  constructor(status: number, message: string) { super(message); this.status = status; }
}

const DEFAULT_LIMIT = 50;
const MAX_LIMIT = 200;

function send(res: ServerResponse, status: number, body?: unknown, headers: Record<string, string> = {}) {
  const text = body === undefined ? "" : JSON.stringify(body);
  res.writeHead(status, { "content-type": "application/json", ...headers });
  res.end(text);
}

async function readJson(req: IncomingMessage): Promise<any> {
  const chunks: Buffer[] = [];
  for await (const c of req) chunks.push(c as Buffer);
  const raw = Buffer.concat(chunks).toString("utf8");
  if (!raw) return {};
  try { return JSON.parse(raw); } catch { throw new HttpError(400, "invalid json"); }
}

function page<T>(items: T[], url: URL): { items: T[]; nextCursor?: string } {
  const rawLimit = Number(url.searchParams.get("limit") ?? DEFAULT_LIMIT);
  const limit = Math.min(Math.max(Number.isFinite(rawLimit) ? Math.floor(rawLimit) : DEFAULT_LIMIT, 1), MAX_LIMIT);
  const cursor = url.searchParams.get("cursor");
  const start = cursor ? Number(cursor) : 0;
  if (!Number.isInteger(start) || start < 0) throw new HttpError(400, "bad cursor");
  const slice = items.slice(start, start + limit);
  const next = start + limit < items.length ? String(start + limit) : undefined;
  return { items: slice, nextCursor: next };
}

function requireStr(v: unknown, name: string): string {
  if (typeof v !== "string" || !v) throw new HttpError(400, `${name} required`);
  return v;
}

function explicitId(ws: Workspace, map: Map<string, unknown>, body: any): string | undefined {
  if (body.id === undefined) return undefined;
  const id = requireStr(body.id, "id");
  if (!/^[A-Za-z0-9]+$/.test(id)) throw new HttpError(400, "id must be letters and digits");
  if (map.has(id)) throw new HttpError(409, "id exists");
  return id;
}

function sourceApi(store: Store, ws: Workspace, url: URL, parts: string[]): unknown {
  const [, kind, id, sub] = parts; // parts[0] === "api"
  if (kind === "users" && !id) {
    const p = page([...ws.users.values()], url);
    return { users: p.items, nextCursor: p.nextCursor };
  }
  if (kind === "channels" && !id) {
    const p = page([...ws.channels.values()], url);
    return { channels: p.items, nextCursor: p.nextCursor };
  }
  if (kind === "channels" && id) {
    const ch = ws.channels.get(id);
    if (!ch) throw new HttpError(404, "channel not found");
    if (!sub) return ch;
    if (sub === "members") {
      const p = page(ws.members.get(id) ?? [], url);
      return { members: p.items, nextCursor: p.nextCursor };
    }
    if (sub === "messages") {
      const p = page([...ws.messages.values()].filter((m) => m.channelId === id), url);
      return { messages: p.items, nextCursor: p.nextCursor };
    }
  }
  if (kind === "messages" && id && !sub) {
    const m = ws.messages.get(id);
    if (!m) throw new HttpError(404, "message not found");
    return m;
  }
  throw new HttpError(404, "not found");
}

function admin(store: Store, req: IncomingMessage, parts: string[], body: any): { status: number; body?: unknown } {
  const method = req.method!;
  if (parts[1] === "workspaces" && parts.length === 2 && method === "POST") {
    const ws = store.createWorkspace();
    return { status: 201, body: { workspaceId: ws.id, token: ws.token } };
  }
  const ws = store.workspaces.get(parts[1] ?? "");
  if (!ws) throw new HttpError(404, "workspace not found");
  const [, , kind, id, sub] = parts;

  if (kind === "webhook" && !id && method === "PUT") {
    ws.webhook = { url: requireStr(body.url, "url"), secret: requireStr(body.secret, "secret") };
    return { status: 200, body: { ok: true } };
  }
  if (kind === "faults" && !id && method === "POST") {
    if (typeof body.status !== "number" || typeof body.count !== "number") throw new HttpError(400, "status and count required");
    ws.fault = { status: body.status, count: body.count, retryAfter: body.retryAfter };
    return { status: 200, body: { ok: true } };
  }

  if (kind === "users") {
    if (method === "POST" && !id) {
      const uid = explicitId(ws, ws.users, body) ?? store.nextId(ws, "U");
      const user = { id: uid, email: requireStr(body.email, "email"), name: requireStr(body.name, "name") };
      ws.users.set(uid, user);
      store.emit(ws, { type: "user.created", userId: uid });
      return { status: 201, body: user };
    }
    const user = id ? ws.users.get(id) : undefined;
    if (!user) throw new HttpError(404, "user not found");
    // No webhook type exists for user changes, so these emit nothing.
    if (method === "PATCH" && !sub) {
      if (typeof body.email === "string") user.email = body.email;
      if (typeof body.name === "string") user.name = body.name;
      return { status: 200, body: user };
    }
    if (method === "DELETE" && !sub) {
      ws.users.delete(id!);
      return { status: 200, body: user };
    }
  }

  if (kind === "channels") {
    if (method === "POST" && !id) {
      const cid = explicitId(ws, ws.channels, body) ?? store.nextId(ws, "C");
      const ch = { id: cid, name: requireStr(body.name, "name"), private: body.private === true };
      ws.channels.set(cid, ch);
      ws.members.set(cid, Array.isArray(body.members) ? body.members.map(String) : []);
      store.emit(ws, { type: "channel.created", channelId: cid });
      return { status: 201, body: ch };
    }
    const ch = id ? ws.channels.get(id) : undefined;
    if (!ch) throw new HttpError(404, "channel not found");
    if (method === "PUT" && sub === "members") {
      if (!Array.isArray(body.members)) throw new HttpError(400, "members required");
      ws.members.set(ch.id, body.members.map(String));
      store.emit(ws, { type: "channel.members_changed", channelId: ch.id });
      return { status: 200, body: { members: ws.members.get(ch.id) } };
    }
    if (method === "PATCH" && !sub) {
      const wasPrivate = ch.private;
      if (typeof body.name === "string") ch.name = body.name;
      if (typeof body.private === "boolean") ch.private = body.private;
      if (ch.private !== wasPrivate) store.emit(ws, { type: "channel.privacy_changed", channelId: ch.id });
      return { status: 200, body: ch };
    }
    if (method === "DELETE" && !sub) {
      ws.channels.delete(ch.id);
      ws.members.delete(ch.id);
      for (const [mid, m] of ws.messages) if (m.channelId === ch.id) ws.messages.delete(mid);
      store.emit(ws, { type: "channel.deleted", channelId: ch.id });
      return { status: 200, body: ch };
    }
  }

  if (kind === "messages") {
    if (method === "POST" && !id) {
      const channelId = requireStr(body.channelId, "channelId");
      if (!ws.channels.has(channelId)) throw new HttpError(404, "channel not found");
      const mid = explicitId(ws, ws.messages, body) ?? store.nextId(ws, "M");
      const msg = {
        id: mid,
        channelId,
        authorId: requireStr(body.authorId, "authorId"),
        text: requireStr(body.text, "text"),
        ts: new Date().toISOString(),
      };
      ws.messages.set(mid, msg);
      store.emit(ws, { type: "message.created", channelId, messageId: mid });
      return { status: 201, body: msg };
    }
    const msg = id ? ws.messages.get(id) : undefined;
    if (!msg) throw new HttpError(404, "message not found");
    if (method === "PATCH" && !sub) {
      msg.text = requireStr(body.text, "text");
      msg.editedTs = new Date().toISOString();
      store.emit(ws, { type: "message.updated", channelId: msg.channelId, messageId: msg.id });
      return { status: 200, body: msg };
    }
    if (method === "DELETE" && !sub) {
      ws.messages.delete(msg.id);
      store.emit(ws, { type: "message.deleted", channelId: msg.channelId, messageId: msg.id });
      return { status: 200, body: msg };
    }
  }
  throw new HttpError(404, "not found");
}

export async function startFakeSource(opts: { port?: number; host?: string } = {}): Promise<FakeSource> {
  const store = new Store();
  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url ?? "/", "http://localhost");
      const parts = url.pathname.split("/").filter(Boolean).map(decodeURIComponent);
      if (parts[0] === "admin") {
        const body = req.method === "GET" ? {} : await readJson(req);
        const out = admin(store, req, parts, body);
        return send(res, out.status, out.body);
      }
      if (parts[0] === "api" && req.method === "GET") {
        const m = /^Bearer (.+)$/.exec(req.headers.authorization ?? "");
        const ws = m ? store.byToken(m[1]) : undefined;
        if (!ws) return send(res, 401, { error: "unauthorized" });
        if (ws.fault && ws.fault.count > 0) {
          const f = ws.fault;
          f.count--;
          const headers: Record<string, string> = {};
          if (f.status === 429) headers["retry-after"] = String(f.retryAfter ?? 1);
          return send(res, f.status, { error: "fault" }, headers);
        }
        return send(res, 200, sourceApi(store, ws, url, parts));
      }
      send(res, 404, { error: "not found" });
    } catch (e) {
      if (e instanceof HttpError) return send(res, e.status, { error: e.message });
      send(res, 500, { error: String((e as Error)?.message ?? e) });
    }
  });
  await new Promise<void>((resolve, reject) => {
    server.once("error", reject);
    server.listen(opts.port ?? 0, opts.host ?? "127.0.0.1", () => resolve());
  });
  const port = (server.address() as AddressInfo).port;
  return {
    url: `http://127.0.0.1:${port}`,
    store,
    waitForDeliveries: (n, t) => store.waitForDeliveries(n, t),
    close: () =>
      new Promise<void>((resolve) => {
        server.closeAllConnections();
        server.close(() => resolve());
      }),
  };
}

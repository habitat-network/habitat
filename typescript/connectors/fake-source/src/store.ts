import { createHmac, randomBytes } from "node:crypto";

export interface User { id: string; email: string; name: string }
export interface Channel { id: string; name: string; private: boolean }
export interface Message {
  id: string;
  channelId: string;
  authorId: string;
  text: string;
  ts: string;
  editedTs?: string;
}
export type EventType =
  | "message.created" | "message.updated" | "message.deleted"
  | "channel.created" | "channel.deleted" | "channel.members_changed" | "channel.privacy_changed"
  | "user.created";
export interface WebhookEvent { type: EventType; channelId?: string; messageId?: string; userId?: string }
export interface Delivery {
  workspaceId: string;
  event: WebhookEvent;
  body: string;
  status?: number;
  error?: string;
}
export interface Fault { status: number; count: number; retryAfter?: number }

export interface Workspace {
  id: string;
  token: string;
  users: Map<string, User>;
  channels: Map<string, Channel>;
  members: Map<string, string[]>;
  messages: Map<string, Message>; // insertion order == creation order
  webhook?: { url: string; secret: string };
  fault?: Fault;
  counters: { U: number; C: number; M: number };
}

export class Store {
  workspaces = new Map<string, Workspace>();
  deliveries: Delivery[] = [];
  private waiters: { n: number; resolve: () => void }[] = [];
  private wsCounter = 0;

  createWorkspace(): Workspace {
    const id = `W${++this.wsCounter}`;
    const ws: Workspace = {
      id,
      token: randomBytes(16).toString("hex"),
      users: new Map(),
      channels: new Map(),
      members: new Map(),
      messages: new Map(),
      counters: { U: 0, C: 0, M: 0 },
    };
    this.workspaces.set(id, ws);
    return ws;
  }

  byToken(token: string): Workspace | undefined {
    for (const ws of this.workspaces.values()) if (ws.token === token) return ws;
    return undefined;
  }

  nextId(ws: Workspace, kind: "U" | "C" | "M"): string {
    return `${kind}${++ws.counters[kind]}`;
  }

  /** Queue an asynchronous webhook delivery; never awaited by the caller. */
  emit(ws: Workspace, event: WebhookEvent): void {
    const hook = ws.webhook;
    if (!hook) return;
    const body = JSON.stringify(event);
    const sig = "sha256=" + createHmac("sha256", hook.secret).update(body).digest("hex");
    const delivery: Delivery = { workspaceId: ws.id, event, body };
    setImmediate(() => {
      fetch(hook.url, {
        method: "POST",
        headers: { "content-type": "application/json", "x-fake-signature": sig },
        body,
      })
        .then((r) => { delivery.status = r.status; })
        .catch((e) => { delivery.error = String(e?.message ?? e); })
        .finally(() => {
          this.deliveries.push(delivery);
          this.waiters = this.waiters.filter((w) => {
            if (this.deliveries.length >= w.n) { w.resolve(); return false; }
            return true;
          });
        });
    });
  }

  waitForDeliveries(n: number, timeoutMs = 5000): Promise<Delivery[]> {
    if (this.deliveries.length >= n) return Promise.resolve(this.deliveries);
    return new Promise((resolve, reject) => {
      const t = setTimeout(
        () => reject(new Error(`timed out waiting for ${n} deliveries, have ${this.deliveries.length}`)),
        timeoutMs,
      );
      this.waiters.push({ n, resolve: () => { clearTimeout(t); resolve(this.deliveries); } });
    });
  }
}

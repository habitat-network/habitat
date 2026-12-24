import { createHmac } from "node:crypto";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { startFakeSource, type FakeSource } from "../src/server.ts";

let src: FakeSource;
let receiver: Server;
let received: { body: string; sig: string }[];
let ws: string;
let token: string;

const admin = async (method: string, path: string, body?: unknown) => {
  const r = await fetch(`${src.url}/admin/${path}`, { method, body: body === undefined ? undefined : JSON.stringify(body) });
  return { status: r.status, json: (await r.json().catch(() => undefined)) as any };
};
const api = (path: string, tok = token) => fetch(`${src.url}/api/${path}`, { headers: { authorization: `Bearer ${tok}` } });

beforeEach(async () => {
  src = await startFakeSource();
  received = [];
  receiver = createServer((req, res) => {
    const chunks: Buffer[] = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      received.push({ body: Buffer.concat(chunks).toString(), sig: String(req.headers["x-fake-signature"]) });
      res.writeHead(200).end();
    });
  });
  await new Promise<void>((r) => receiver.listen(0, "127.0.0.1", () => r()));
  const w = (await admin("POST", "workspaces")).json;
  ws = w.workspaceId;
  token = w.token;
});
afterEach(async () => {
  await src.close();
  receiver.closeAllConnections();
  await new Promise((r) => receiver.close(r));
});

const hook = async () => {
  const url = `http://127.0.0.1:${(receiver.address() as AddressInfo).port}/hook`;
  await admin("PUT", `${ws}/webhook`, { url, secret: "s3cret" });
};
const events = () => received.map((r) => JSON.parse(r.body));

describe("source API", () => {
  it("requires the workspace bearer token", async () => {
    expect((await api("channels", "nope")).status).toBe(401);
    expect((await fetch(`${src.url}/api/channels`)).status).toBe(401);
    expect((await api("channels")).status).toBe(200);
  });

  it("pages every item exactly once with limit=2", async () => {
    for (let i = 0; i < 5; i++) await admin("POST", `${ws}/users`, { email: `u${i}@x.io`, name: `U${i}` });
    const { json: ch } = await admin("POST", `${ws}/channels`, { name: "general" });
    for (let i = 0; i < 5; i++) await admin("POST", `${ws}/messages`, { channelId: ch.id, authorId: "U1", text: `m${i}` });
    await admin("PUT", `${ws}/channels/${ch.id}/members`, { members: ["U1", "U2", "U3", "U4", "U5"] });

    const walk = async (path: string, key: string) => {
      const out: any[] = [];
      let cursor: string | undefined;
      do {
        const q = `limit=2${cursor ? `&cursor=${cursor}` : ""}`;
        const body: any = await (await api(`${path}${path.includes("?") ? "&" : "?"}${q}`)).json();
        out.push(...body[key]);
        cursor = body.nextCursor;
      } while (cursor);
      return out;
    };
    const users = await walk("users", "users");
    expect(users.map((u) => u.id)).toEqual(["U1", "U2", "U3", "U4", "U5"]);
    const msgs = await walk(`channels/${ch.id}/messages`, "messages");
    expect(msgs.map((m) => m.text)).toEqual(["m0", "m1", "m2", "m3", "m4"]);
    expect(await walk(`channels/${ch.id}/members`, "members")).toEqual(["U1", "U2", "U3", "U4", "U5"]);
    expect((await walk("channels", "channels")).map((c) => c.id)).toEqual([ch.id]);
    expect(await (await api(`messages/${msgs[0].id}`)).json()).toMatchObject({ text: "m0", channelId: ch.id });
    expect((await api("messages/nope")).status).toBe(404);
    expect((await api("channels/nope")).status).toBe(404);
  });

  it("honours explicit ids and generates unique valid ones", async () => {
    const a = (await admin("POST", `${ws}/channels`, { id: "Cgeneral", name: "g" })).json;
    expect(a.id).toBe("Cgeneral");
    const b = (await admin("POST", `${ws}/channels`, { name: "b" })).json;
    const c = (await admin("POST", `${ws}/channels`, { name: "c" })).json;
    expect(b.id).toMatch(/^C[0-9]+$/);
    expect(b.id).not.toBe(c.id);
    expect((await admin("POST", `${ws}/channels`, { id: "Cgeneral", name: "dup" })).status).toBe(409);
  });

  it("answers a fault with 429 and Retry-After, then recovers", async () => {
    await admin("POST", `${ws}/faults`, { status: 429, count: 2, retryAfter: 7 });
    for (let i = 0; i < 2; i++) {
      const r = await api("channels");
      expect(r.status).toBe(429);
      expect(r.headers.get("retry-after")).toBe("7");
    }
    expect((await api("channels")).status).toBe(200);
    await admin("POST", `${ws}/faults`, { status: 500, count: 1 });
    expect((await api("channels")).status).toBe(500);
    expect((await api("channels")).status).toBe(200);
  });
});

describe("webhooks", () => {
  it("posts a correctly signed webhook after the admin call responds", async () => {
    await hook();
    await admin("POST", `${ws}/channels`, { name: "general" });
    await src.waitForDeliveries(1);
    expect(received).toHaveLength(1);
    const expected = "sha256=" + createHmac("sha256", "s3cret").update(received[0].body).digest("hex");
    expect(received[0].sig).toBe(expected);
    expect(events()[0]).toMatchObject({ type: "channel.created", channelId: "C1" });
    expect(src.store.deliveries[0]).toMatchObject({ status: 200 });
  });

  it("emits exactly one event of the right type per mutation", async () => {
    await hook();
    const u = (await admin("POST", `${ws}/users`, { email: "a@x.io", name: "A" })).json;
    const ch = (await admin("POST", `${ws}/channels`, { name: "g" })).json;
    const m = (await admin("POST", `${ws}/messages`, { channelId: ch.id, authorId: u.id, text: "hi" })).json;
    const edited = (await admin("PATCH", `${ws}/messages/${m.id}`, { text: "hey" })).json;
    expect(edited.editedTs).toBeTruthy();
    await admin("PUT", `${ws}/channels/${ch.id}/members`, { members: [u.id] });
    await admin("PATCH", `${ws}/channels/${ch.id}`, { name: "renamed" }); // no event
    await admin("PATCH", `${ws}/channels/${ch.id}`, { private: true });
    await admin("DELETE", `${ws}/messages/${m.id}`);
    const m2 = (await admin("POST", `${ws}/messages`, { channelId: ch.id, authorId: u.id, text: "bye" })).json;
    await admin("DELETE", `${ws}/channels/${ch.id}`);
    await src.waitForDeliveries(9);
    await new Promise((r) => setTimeout(r, 50));
    const byType = (t: string) => events().filter((e) => e.type === t);
    expect(events()).toHaveLength(9);
    expect(byType("user.created")).toEqual([{ type: "user.created", userId: u.id }]);
    expect(byType("channel.created")).toEqual([{ type: "channel.created", channelId: ch.id }]);
    expect(byType("message.created")).toHaveLength(2);
    expect(byType("message.updated")).toEqual([{ type: "message.updated", channelId: ch.id, messageId: m.id }]);
    expect(byType("channel.members_changed")).toEqual([{ type: "channel.members_changed", channelId: ch.id }]);
    expect(byType("channel.privacy_changed")).toEqual([{ type: "channel.privacy_changed", channelId: ch.id }]);
    expect(byType("message.deleted")).toEqual([{ type: "message.deleted", channelId: ch.id, messageId: m.id }]);
    expect(byType("channel.deleted")).toEqual([{ type: "channel.deleted", channelId: ch.id }]);
    // deleting a channel removes its messages without per-message events
    expect((await api(`messages/${m2.id}`)).status).toBe(404);
  });

  it("records a failed delivery without retrying", async () => {
    await admin("PUT", `${ws}/webhook`, { url: "http://127.0.0.1:1/none", secret: "x" });
    await admin("POST", `${ws}/channels`, { name: "g" });
    await src.waitForDeliveries(1);
    await new Promise((r) => setTimeout(r, 100));
    expect(src.store.deliveries).toHaveLength(1);
    expect(src.store.deliveries[0].error).toBeTruthy();
  });
});

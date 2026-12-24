import { createHmac } from "node:crypto";
import { createServer } from "node:http";
import { afterEach, describe, expect, it } from "vitest";

import { startFakeSlack, type FakeSlackServer } from "../src/testing/server.ts";

const app = { clientId: "cid", clientSecret: "csec", signingSecret: "sign" };
let server: FakeSlackServer | undefined;
afterEach(async () => server?.close());

describe("fake Slack server", () => {
  it("installs through the OAuth pages and serves the Web API with the bot token", async () => {
    server = await startFakeSlack({ app });
    const auth = await fetch(
      `${server.url}/oauth/v2/authorize?client_id=cid&state=s1&redirect_uri=${encodeURIComponent("https://app.example/cb")}`,
      { redirect: "manual" },
    );
    const back = new URL(auth.headers.get("location")!);
    expect(back.searchParams.get("state")).toBe("s1");
    const form = new URLSearchParams({
      client_id: "cid",
      client_secret: "csec",
      code: back.searchParams.get("code")!,
    });
    const tok: any = await (
      await fetch(`${server.url}/api/oauth.v2.access`, {
        method: "POST",
        body: form,
      })
    ).json();
    expect(tok).toMatchObject({
      ok: true,
      token_type: "bot",
      team: { id: server.slack.teamId },
    });
    // A code is used once.
    const again = await (
      await fetch(`${server.url}/api/oauth.v2.access`, {
        method: "POST",
        body: form,
      })
    ).json();
    expect(again).toMatchObject({ ok: false, error: "invalid_code" });

    const list = await fetch(`${server.url}/api/conversations.list`, {
      headers: { authorization: `Bearer ${tok.access_token}` },
    });
    expect(await list.json()).toMatchObject({ ok: true, channels: [] });
  });

  it("delivers the events an admin change causes, signed", async () => {
    const got: { body: string; ts: string; sig: string }[] = [];
    const sink = createServer(async (req, res) => {
      let body = "";
      for await (const c of req) body += c;
      got.push({
        body,
        ts: String(req.headers["x-slack-request-timestamp"]),
        sig: String(req.headers["x-slack-signature"]),
      });
      res.end();
    });
    await new Promise<void>((r) => sink.listen(0, "127.0.0.1", r));
    const port = (sink.address() as { port: number }).port;
    try {
      server = await startFakeSlack({ app });
      await fetch(`${server.url}/admin/events-url`, {
        method: "PUT",
        body: JSON.stringify({ url: `http://127.0.0.1:${port}/events` }),
      });
      const user: any = await (
        await fetch(`${server.url}/admin/users`, {
          method: "POST",
          body: JSON.stringify({ name: "olive" }),
        })
      ).json();
      const ch: any = await (
        await fetch(`${server.url}/admin/channels`, {
          method: "POST",
          body: JSON.stringify({ name: "general", members: [user.id] }),
        })
      ).json();
      got.length = 0;
      await fetch(`${server.url}/admin/messages`, {
        method: "POST",
        body: JSON.stringify({ channel: ch.id, user: user.id, text: "hi" }),
      });
      expect(got).toHaveLength(1);
      const { body, ts, sig } = got[0]!;
      // thread_ts posts a reply into that message's thread.
      const parent = JSON.parse(body).event.ts;
      await fetch(`${server.url}/admin/messages`, {
        method: "POST",
        body: JSON.stringify({
          channel: ch.id,
          user: user.id,
          text: "re",
          thread_ts: parent,
        }),
      });
      expect(JSON.parse(got.at(-1)!.body).event).toMatchObject({
        type: "message",
        text: "re",
        thread_ts: parent,
      });
      expect(JSON.parse(body)).toMatchObject({
        type: "event_callback",
        event: { type: "message", text: "hi" },
      });
      expect(sig).toBe(
        "v0=" +
          createHmac("sha256", "sign").update(`v0:${ts}:${body}`).digest("hex"),
      );
    } finally {
      await new Promise((r) => sink.close(r));
    }
  });
});

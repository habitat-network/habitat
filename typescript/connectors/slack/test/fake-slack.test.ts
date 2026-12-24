import { describe, expect, it } from "vitest";

import { FakeSlack } from "../src/testing/fake-slack.ts";

function call(
  slack: FakeSlack,
  method: string,
  params: Record<string, string> = {},
  post = false,
) {
  const q = new URLSearchParams(params).toString();
  const req = post
    ? new Request(`https://slack.com/api/${method}`, {
        method: "POST",
        headers: {
          authorization: `Bearer ${slack.token}`,
          "content-type": "application/x-www-form-urlencoded",
        },
        body: q,
      })
    : new Request(`https://slack.com/api/${method}${q ? `?${q}` : ""}`, {
        headers: { authorization: `Bearer ${slack.token}` },
      });
  return slack.handle(req).then(async (r) => ({
    status: r.status,
    headers: r.headers,
    body: (await r.json()) as any,
  }));
}

describe("FakeSlack", () => {
  it("pages with next_cursor, empty on the last page", async () => {
    const slack = new FakeSlack();
    for (const n of ["a", "b", "c"]) slack.addChannel({ name: n });
    const first = await call(slack, "conversations.list", { limit: "2" });
    expect(first.body.ok).toBe(true);
    expect(first.body.channels.map((c: any) => c.name)).toEqual(["a", "b"]);
    expect(first.body.response_metadata.next_cursor).not.toBe("");
    const second = await call(slack, "conversations.list", {
      limit: "2",
      cursor: first.body.response_metadata.next_cursor,
    });
    expect(second.body.channels.map((c: any) => c.name)).toEqual(["c"]);
    expect(second.body.response_metadata.next_cursor).toBe("");
    expect(
      (await call(slack, "conversations.list", { cursor: "bogus" })).body,
    ).toEqual({ ok: false, error: "invalid_cursor" });
  });

  it("filters archived channels only when asked, and lists public channels by default", async () => {
    const slack = new FakeSlack();
    const a = slack.addChannel({ name: "a" });
    slack.addChannel({ name: "p", private: true });
    slack.archive(a);
    expect(
      (await call(slack, "conversations.list")).body.channels.map(
        (c: any) => c.name,
      ),
    ).toEqual(["a"]);
    expect(
      (await call(slack, "conversations.list", { exclude_archived: "true" }))
        .body.channels,
    ).toEqual([]);
    const both = await call(slack, "conversations.list", {
      types: "public_channel,private_channel",
    });
    expect(
      both.body.channels.map((c: any) => [c.name, c.is_private, c.is_archived]),
    ).toEqual([
      ["a", false, true],
      ["p", true, false],
    ]);
  });

  it("hides private channels the bot is not in; refuses history of public ones", async () => {
    const slack = new FakeSlack();
    const pub = slack.addChannel({ name: "pub", bot: false });
    const priv = slack.addChannel({ name: "priv", private: true, bot: false });
    expect(
      (await call(slack, "conversations.info", { channel: priv })).body.error,
    ).toBe("channel_not_found");
    expect(
      (await call(slack, "conversations.members", { channel: priv })).body
        .error,
    ).toBe("channel_not_found");
    expect(
      (await call(slack, "conversations.info", { channel: pub })).body.channel
        .is_member,
    ).toBe(false);
    expect(
      (await call(slack, "conversations.history", { channel: pub })).body.error,
    ).toBe("not_in_channel");
  });

  it("history is newest first, honours oldest/latest/inclusive, and reads a form-encoded POST", async () => {
    const slack = new FakeSlack();
    const ch = slack.addChannel({ name: "c" });
    const ts = ["1", "2", "3"].map((t) => slack.post(ch, "U1", t));
    const all = await call(
      slack,
      "conversations.history",
      { channel: ch },
      true,
    );
    expect(all.body.messages.map((m: any) => m.text)).toEqual(["3", "2", "1"]);
    expect(all.body.has_more).toBe(false);
    const one = await call(slack, "conversations.history", {
      channel: ch,
      oldest: ts[1]!,
      latest: ts[1]!,
      inclusive: "true",
      limit: "1",
    });
    expect(one.body.messages.map((m: any) => m.ts)).toEqual([ts[1]]);
    const none = await call(slack, "conversations.history", {
      channel: ch,
      oldest: ts[1]!,
      latest: ts[1]!,
    });
    expect(none.body.messages).toEqual([]);
  });

  it("replies are the parent then its replies, oldest first, paged; a deleted parent's thread is not found", async () => {
    const slack = new FakeSlack();
    const ch = slack.addChannel({ name: "c" });
    const parent = slack.post(ch, "U1", "p");
    const r = ["r1", "r2", "r3"].map((t) =>
      slack.post(ch, "U2", t, { thread_ts: parent }),
    );
    const first = await call(slack, "conversations.replies", {
      channel: ch,
      ts: parent,
      limit: "2",
    });
    expect(first.body.messages.map((m: any) => m.text)).toEqual(["p", "r1"]);
    expect(first.body.has_more).toBe(true);
    const rest = await call(slack, "conversations.replies", {
      channel: ch,
      ts: parent,
      cursor: first.body.response_metadata.next_cursor,
    });
    expect(rest.body.messages.map((m: any) => m.text)).toEqual(["r2", "r3"]);
    expect(rest.body.messages[0].thread_ts).toBe(parent);
    const one = await call(slack, "conversations.replies", {
      channel: ch,
      ts: parent,
      oldest: r[1]!,
      latest: r[1]!,
      inclusive: "true",
    });
    expect(one.body.messages.map((m: any) => m.ts)).toEqual([r[1]]);
    expect(slack.repliesOf(ch).map((m) => m.text)).toEqual(["r1", "r2", "r3"]);
    // A message with no replies is a thread of one.
    const lone = slack.post(ch, "U1", "lone");
    expect(
      (
        await call(slack, "conversations.replies", { channel: ch, ts: lone })
      ).body.messages.map((m: any) => m.text),
    ).toEqual(["lone"]);
    slack.remove(ch, parent);
    expect(
      (await call(slack, "conversations.replies", { channel: ch, ts: parent }))
        .body.error,
    ).toBe("thread_not_found");
    expect(slack.repliesOf(ch)).toEqual([]);
  });

  it("conversationOf is the channel as conversations.info returns it", async () => {
    const slack = new FakeSlack();
    const ch = slack.addChannel({ name: "c" });
    slack.rename(ch, "d");
    expect(
      (await call(slack, "conversations.info", { channel: ch })).body.channel,
    ).toEqual(slack.conversationOf(ch));
    expect(slack.conversationOf(ch).name).toBe("d");
  });

  it("users.info and the rate-limit fault", async () => {
    const slack = new FakeSlack();
    slack.addUser({ id: "U1", name: "a", email: "a@example.com" });
    expect(
      (await call(slack, "users.info", { user: "U1" })).body.user.profile.email,
    ).toBe("a@example.com");
    expect((await call(slack, "users.info", { user: "U2" })).body).toEqual({
      ok: false,
      error: "user_not_found",
    });
    slack.fault({ status: 429, count: 1, retryAfter: 3, method: "users.info" });
    const limited = await call(slack, "users.info", { user: "U1" });
    expect(limited.status).toBe(429);
    expect(limited.headers.get("retry-after")).toBe("3");
    expect(limited.body).toEqual({ ok: false, error: "ratelimited" });
    expect((await call(slack, "nope.method")).body.error).toBe(
      "unknown_method",
    );
  });

  it("delivers channel events only while the bot is in the channel", async () => {
    const slack = new FakeSlack();
    const out = slack.addChannel({ name: "out", bot: false });
    slack.takeEvents();
    slack.post(out, "U1", "x");
    expect(slack.takeEvents()).toEqual([]);
    slack.join(out, slack.botUserId);
    const [joined] = slack.takeEvents();
    expect(joined!.event).toMatchObject({
      type: "member_joined_channel",
      user: "UBOT",
      channel: out,
    });
    expect(joined!.authorizations[0]!.user_id).toBe("UBOT");
  });
});

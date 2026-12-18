import { describe, expect, it } from "vitest";

import {
  ConnectionUnavailable,
  RateLimited,
  type SourceFetch,
} from "@habitat-network/connector-sdk";

import { DriveClient, GONE } from "../src/source.ts";
import { FakeDrive } from "../src/testing/fake-drive.ts";

function reply(
  status: number,
  body: unknown,
  headers: Record<string, string> = {},
): SourceFetch {
  return async () => new Response(JSON.stringify(body), { status, headers });
}

describe("drive client", () => {
  it("pages files with pageToken, asking for every drive's items but not trashed ones", async () => {
    const paths: string[] = [];
    const client = new DriveClient(async (path) => {
      paths.push(path);
      const token = new URL(path, "https://x").searchParams.get("pageToken");
      return new Response(
        JSON.stringify(
          token
            ? { files: [{ id: "b" }] }
            : { files: [{ id: "a" }], nextPageToken: "p2" },
        ),
      );
    }, 1);
    const first = await client.listFiles("folder");
    expect(first).toEqual({ items: [{ id: "a" }], nextCursor: "p2" });
    const q = new URL(paths[0]!, "https://x").searchParams;
    expect(q.get("corpora")).toBe("allDrives");
    expect(q.get("includeItemsFromAllDrives")).toBe("true");
    expect(q.get("supportsAllDrives")).toBe("true");
    expect(q.get("q")).toBe(
      "trashed = false and mimeType = 'application/vnd.google-apps.folder'",
    );
    expect(q.get("pageSize")).toBe("1");
    expect(await client.listFiles("folder", first.nextCursor)).toEqual({
      items: [{ id: "b" }],
      nextCursor: undefined,
    });
  });

  it("reads every page of a group's members, nested groups flattened", async () => {
    const paths: string[] = [];
    const client = new DriveClient(async (path) => {
      paths.push(path);
      const token = new URL(path, "https://x").searchParams.get("pageToken");
      return new Response(
        JSON.stringify(
          token
            ? { members: [{ email: "b@x.com", type: "USER" }] }
            : {
                members: [{ email: "a@x.com", type: "USER" }],
                nextPageToken: "n",
              },
        ),
      );
    }, 1);
    expect(await client.allGroupMembers("eng@x.com")).toEqual([
      { email: "a@x.com", type: "USER" },
      { email: "b@x.com", type: "USER" },
    ]);
    expect(paths[0]).toBe(
      "/admin/directory/v1/groups/eng%40x.com/members?includeDerivedMembership=true&maxResults=1",
    );
  });

  it("lists the domain's users with the Directory API", async () => {
    const d = new FakeDrive();
    d.addUser("alice");
    const client = new DriveClient(
      async (path) =>
        d.handle(
          new Request(`https://www.googleapis.com${path}`, {
            headers: { authorization: `Bearer ${d.token}` },
          }),
        ),
      1,
    );
    expect((await client.allUsers()).map((u) => u.primaryEmail)).toEqual([
      "admin@example.com",
      "alice@example.com",
    ]);
  });

  it("finds a missing or trashed file gone", async () => {
    expect(
      await new DriveClient(reply(404, { error: { code: 404 } })).getFile("x"),
    ).toBe(GONE);
    expect(
      await new DriveClient(reply(200, { id: "x", trashed: true })).getFile(
        "x",
      ),
    ).toBe(GONE);
  });

  it("retries rate limits: 429, and 403 with a rate limit reason", async () => {
    await expect(
      new DriveClient(reply(429, {}, { "retry-after": "7" })).listDrives(),
    ).rejects.toMatchObject({ retryAfterSeconds: 7 });
    const limited = new DriveClient(
      reply(403, {
        error: { code: 403, errors: [{ reason: "userRateLimitExceeded" }] },
      }),
    ).listDrives();
    await expect(limited).rejects.toBeInstanceOf(RateLimited);
  });

  it("needs an admin for a refused token or a missing scope", async () => {
    await expect(
      new DriveClient(reply(401, {})).listDrives(),
    ).rejects.toBeInstanceOf(ConnectionUnavailable);
    const scope = new DriveClient(
      reply(403, {
        error: {
          code: 403,
          message: "Insufficient Permission",
          errors: [{ reason: "insufficientPermissions" }],
        },
      }),
    ).allGroupMembers("g@x.com");
    await expect(scope).rejects.toThrow(/Insufficient Permission/);
  });
});

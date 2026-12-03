import { describe, expect, it } from "vitest";
import { backendLabel, groupBySource, sourceStatus } from "@/lib/searchSources";

const backend = (id: string, status = "ok", count = 1) => ({
  id,
  kind: id === "records" ? "records" : "mcp",
  name: id,
  status,
  count,
});

describe("groupBySource", () => {
  it("maps each search tool to its server's datasource", () => {
    const groups = groupBySource(
      [
        backend("records"),
        backend("mcp:team-chat/slack-messages", "ok", 3),
        backend("mcp:docs/google-drive-files"),
        backend("mcp:wiki/wiki-search", "error"),
      ],
      [
        {
          id: "team-chat",
          name: "team-chat",
          authType: "oauth",
          description: "Our Slack",
        },
        { id: "wiki", name: "my-wiki", authType: "manual" },
      ],
    );
    expect(groups.map((g) => [g.id, g.display.name, g.display.icon])).toEqual([
      ["records", "Habitat", null],
      ["team-chat", "Slack", "/connectors/slack.svg"],
      ["docs", "Google Drive", "/connectors/google-drive.svg"],
      ["wiki", "My Wiki", null],
    ]);
    expect(groups[0].display.isRecords).toBe(true);
    expect(groups[1].display).toMatchObject({
      server: "team-chat",
      description: "Our Slack",
    });
  });

  it("groups several tools of one server", () => {
    const groups = groupBySource(
      [backend("mcp:g/gmail-threads"), backend("mcp:g/other", "pending")],
      [],
    );
    expect(groups).toHaveLength(1);
    expect(groups[0].backends.map(backendLabel)).toEqual(["Emails", "other"]);
    expect(sourceStatus(groups[0].backends)).toEqual({ status: "pending" });
  });
});

describe("sourceStatus", () => {
  it("sums ok backends and reports a datasource with none ok as failed", () => {
    expect(
      sourceStatus([
        backend("a", "ok", 2),
        backend("b", "error"),
        backend("c", "ok", 3),
      ]),
    ).toEqual({ status: "ok", count: 5 });
    expect(sourceStatus([backend("a", "not_connected")])).toMatchObject({
      status: "failed",
    });
  });
});

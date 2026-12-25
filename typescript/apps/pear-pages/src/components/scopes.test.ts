import { describe, expect, it } from "vitest";
import { methodsByAudience, sectionsFor, signsIn } from "./scopes";

describe("sectionsFor", () => {
  it("leaves credential scopes to the Connected accounts section", () => {
    expect(
      sectionsFor([
        { scope: "credential:openai.com?action=proxy", resource: "credential" },
      ]),
    ).toEqual([]);
  });

  const described = [
    { scope: "atproto", resource: "atproto" },
    {
      scope: "include:network.habitat.authGroup",
      resource: "include",
      nsid: "network.habitat.authGroup",
      title: "Habitat group",
      detail: "Manage the group's docs.",
      permissions: [{ resource: "rpc", aud: "*", lxm: ["b.m", "a.m"] }],
    },
    {
      scope: "include:com.example.unknown",
      resource: "include",
      nsid: "com.example.unknown",
    },
    {
      scope: "space:org.atgrp.meta?authority=*&action=read",
      resource: "space",
      permissions: [{ resource: "space", spaceType: "org.atgrp.meta" }],
    },
    {
      scope: "space:org.atgrp.members?authority=*&action=read",
      resource: "space",
      permissions: [{ resource: "space", spaceType: "org.atgrp.members" }],
    },
    { scope: "weird", resource: "" },
  ];

  it("puts permission sets first, titled by their lexicon", () => {
    const sections = sectionsFor(described);
    expect(sections.map((s) => s.title)).toEqual([
      "Habitat group",
      "com.example.unknown",
      "Spaces",
      "Other access",
    ]);
    expect(sections[0].detail).toBe("Manage the group's docs.");
    expect(sections[0].nsid).toBeUndefined();
    // An unresolved set falls back to its NSID.
    expect(sections[1].nsid).toBe("com.example.unknown");
    expect(sections[1].permissions).toEqual([]);
  });

  it("gathers plain scopes of one kind into one section", () => {
    const spaces = sectionsFor(described).find((s) => s.kind === "space")!;
    expect(spaces.permissions.map((p) => p.spaceType)).toEqual([
      "org.atgrp.meta",
      "org.atgrp.members",
    ]);
  });

  it("keeps unparsed scopes as raw strings", () => {
    const other = sectionsFor(described).find((s) => s.kind === "other")!;
    expect(other.raw).toEqual(["weird"]);
  });

  it("states sign-in separately", () => {
    expect(signsIn(described)).toBe(true);
    expect(sectionsFor(described).some((s) => s.key === "atproto")).toBe(false);
  });
});

describe("sectionsFor an MCP scope", () => {
  it("explains it as tools", () => {
    expect(sectionsFor([{ scope: "mcp", resource: "mcp" }])).toMatchObject([
      {
        kind: "mcp",
        title: "Tools",
        detail: "Search your organization's data and use its connected tools.",
        raw: ["mcp"],
      },
    ]);
  });

  it("names every MCP scope asked for in one section", () => {
    const sections = sectionsFor([
      { scope: "mcp", resource: "mcp" },
      { scope: "mcp_tool:github", resource: "mcp" },
    ]);
    expect(sections.map((s) => s.title)).toEqual(["Tools"]);
    expect(sections[0].raw).toEqual(["mcp", "mcp_tool:github"]);
  });
});

describe("methodsByAudience", () => {
  it("sorts methods per audience", () => {
    expect(
      methodsByAudience([
        { resource: "rpc", aud: "*", lxm: ["b.m", "a.m"] },
        { resource: "space" },
      ]),
    ).toEqual([["*", ["a.m", "b.m"]]]);
  });
});

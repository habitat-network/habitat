import { describe, expect, it } from "vitest";
import { mcpLine, methodsByAudience, sectionsFor, signsIn } from "./scopes";

describe("sectionsFor", () => {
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

describe("mcp scopes", () => {
  it("reads each kind as a sentence", () => {
    expect(
      mcpLine({
        scope: "mcp_tool:slack?tools=a&tools=b",
        resource: "mcp_tool",
        server: "slack",
        tools: ["a", "b"],
      }),
    ).toBe("Use a, b of slack");
    expect(
      mcpLine({ scope: "mcp_tool:*", resource: "mcp_tool", server: "*" }),
    ).toBe("Use all tools of all connected apps");
    expect(
      mcpLine({ scope: "mcp_res:slack", resource: "mcp_res", server: "slack" }),
    ).toBe("Read slack's resources");
    expect(
      mcpLine({ scope: "mcp_prompt:*", resource: "mcp_prompt", server: "*" }),
    ).toBe("Use all connected apps' prompts");
  });

  it("gathers them into one section", () => {
    const sections = sectionsFor([
      { scope: "mcp_res:slack", resource: "mcp_res", server: "slack" },
      { scope: "mcp_prompt:slack", resource: "mcp_prompt", server: "slack" },
    ]);
    expect(sections).toHaveLength(1);
    expect(sections[0].kind).toBe("mcp");
    expect(sections[0].lines).toEqual([
      "Read slack's resources",
      "Use slack's prompts",
    ]);
  });
});

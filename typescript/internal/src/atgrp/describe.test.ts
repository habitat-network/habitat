import { describe, expect, it } from "vitest";
import { describePermission, PERMISSION_PRESETS, sameScope } from "./describe";
import { PermissionSet, permissionError } from "./permissions";

const group = "did:plc:group";

// pear's admin role, as internal/atgrp/store.go writes it (Go escapes "*").
const ADMIN = [
  "space:*?collection=*&manage=create&manage=update&manage=delete",
  "include:org.atgrp.authManageMembers",
  "rpc?aud=%2A&lxm=network.habitat.credential.listClients&lxm=network.habitat.credential.deleteClient&lxm=network.habitat.llm.addConnection&lxm=network.habitat.llm.updateConnection&lxm=network.habitat.llm.removeConnection&lxm=network.habitat.search.listCollections&lxm=network.habitat.search.addCollection&lxm=network.habitat.search.removeCollection&lxm=network.habitat.mcp.addServer&lxm=network.habitat.mcp.updateServer&lxm=network.habitat.mcp.removeServer",
];

describe("describePermission", () => {
  it("names presets and expands permission sets", () => {
    const d = describePermission("include:org.atgrp.authManageBasic");
    expect(d.title).toBe("Group profile");
    expect(d.error).toBeNull();
    expect(d.expandsTo).toEqual([
      "space:org.atgrp.meta?authority=self&skey=self&collection=org.atgrp.about&action=read&action=create&action=update&action=delete",
      "space:org.atgrp.members?authority=self&skey=self&collection=org.atgrp.rule&action=read&action=create&action=update&action=delete",
    ]);
  });

  it("reads pear's admin role", () => {
    expect(ADMIN.map((s) => describePermission(s).title)).toEqual([
      "All group spaces",
      "Group members",
      "MCP servers, AI and search settings, Connector clients",
    ]);
  });

  it("reads an admin role written before connector clients", () => {
    expect(
      describePermission(
        "rpc?aud=%2A&lxm=network.habitat.llm.addConnection&lxm=network.habitat.llm.updateConnection&lxm=network.habitat.llm.removeConnection&lxm=network.habitat.search.listCollections&lxm=network.habitat.search.addCollection&lxm=network.habitat.search.removeCollection&lxm=network.habitat.mcp.addServer&lxm=network.habitat.mcp.updateServer&lxm=network.habitat.mcp.removeServer",
      ).title,
    ).toBe("MCP servers, AI and search settings");
  });

  it("describes other space and rpc scopes", () => {
    expect(
      describePermission(
        "space:com.example.doc?collection=com.example.page&action=read",
      ).detail,
    ).toBe("Read com.example.page records in com.example.doc spaces.");
    expect(describePermission("rpc:com.example.ping?aud=*").title).toBe(
      "Call com.example.ping",
    );
  });

  it("flags scopes pear can't use", () => {
    const d = describePermission("blob:image/*");
    expect(d.title).toBe("Unrecognized permission");
    expect(d.error).not.toBeNull();
  });

  it("offers only valid presets", () => {
    for (const p of PERMISSION_PRESETS)
      expect(permissionError(p.scope)).toBeNull();
  });
});

describe("sameScope", () => {
  it("ignores parameter order and escaping", () => {
    expect(sameScope("rpc?aud=%2A&lxm=a.b.c", "rpc?lxm=a.b.c&aud=*")).toBe(
      true,
    );
    expect(sameScope("rpc?aud=*&lxm=a.b.c", "rpc?aud=*&lxm=a.b.d")).toBe(false);
  });
});

describe("PermissionSet.allowsScope", () => {
  const admin = PermissionSet.parse(group, ADMIN);
  it("lets admins give what they hold", () => {
    expect(admin.allowsScope(group, "include:org.atgrp.authManageBasic")).toBe(
      true,
    );
    expect(
      admin.allowsScope(group, "include:org.atgrp.authManageMembers"),
    ).toBe(true);
    expect(
      admin.allowsScope(group, "rpc?aud=*&lxm=network.habitat.mcp.addServer"),
    ).toBe(true);
  });
  it("refuses what they don't, and invalid scopes", () => {
    // authManageAdmin carries moderation methods the admin role lacks.
    expect(admin.allowsScope(group, "include:org.atgrp.authManageAdmin")).toBe(
      false,
    );
    expect(admin.allowsScope(group, "rpc:com.example.ping?aud=*")).toBe(false);
    expect(admin.allowsScope(group, "nonsense")).toBe(false);
  });
});

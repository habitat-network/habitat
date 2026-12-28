import { access, readMemberships, readRole } from "internal/atgrp";
import { describe, expect, it } from "vitest";
import { groupCapabilities } from "@/server/group/access";

const ORG = "did:web:org.example";

// The admin role as pear creates it: every space, member management, and
// rpc: permission for Habitat's configuration methods.
const admin = readRole({
  rkey: "admin",
  value: {
    displayName: "Admin",
    canAssign: ["*"],
    permissions: [
      "space:*?collection=*&manage=create&manage=update&manage=delete",
      "include:org.atgrp.authManageMembers",
      "rpc?lxm=network.habitat.mcp.addServer&lxm=network.habitat.mcp.updateServer&lxm=network.habitat.mcp.removeServer&aud=*",
    ],
  },
});
const member = readRole({
  rkey: "member",
  value: { displayName: "Member", default: true },
});
// A custom role granted only the MCP configuration methods.
const mcpAdmin = readRole({
  rkey: "mcp-admin",
  value: {
    displayName: "MCP admin",
    permissions: ["rpc:network.habitat.mcp.addServer?aud=*"],
  },
});
const roles = [admin, member, mcpAdmin];

const capsOf = (did: string, held: string[]) =>
  groupCapabilities(
    ORG,
    access(
      ORG,
      did,
      readMemberships([{ rkey: did, value: { roles: held } }], []),
      roles,
    ),
  );

describe("groupCapabilities", () => {
  it("lets an admin configure MCP servers", () => {
    expect(capsOf("did:plc:alice", ["admin", "member"]).configureMcp).toBe(
      true,
    );
  });

  it("follows the rpc: permission, not the role's name", () => {
    const caps = capsOf("did:plc:carol", ["member", "mcp-admin"]);
    expect(caps.configureMcp).toBe(true);
    expect(caps.editRoles).toBe(false);
  });

  it("lets only an admin configure connectors", () => {
    const may = (...roles: string[]) =>
      capsOf("did:plc:dan", roles).configureConnectors;
    expect(may("admin", "member")).toBe(true);
    expect(may("member")).toBe(false);
    expect(may("member", "mcp-admin")).toBe(false);
  });

  it("gives a plain member no MCP configuration", () => {
    expect(capsOf("did:plc:bob", ["member"]).configureMcp).toBe(false);
  });
});

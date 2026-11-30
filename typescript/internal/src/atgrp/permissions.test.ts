import { describe, expect, it } from "vitest";
import { PermissionSet } from "./permissions";

const group = "did:plc:group";
const meta = { type: "org.atgrp.meta", authority: group, key: "self" };
const members = { type: "org.atgrp.members", authority: group, key: "self" };
const inbox = { type: "org.atgrp.inbox", authority: "*", key: "self" };

describe("PermissionSet", () => {
  it("expands a permission set for the group", () => {
    const p = PermissionSet.parse(group, [
      "include:org.atgrp.authManageMembers",
    ]);
    expect(p.allowsRecord(members, "org.atgrp.membership", "update")).toBe(
      true,
    );
    expect(p.allowsRecord(members, "org.atgrp.role", "update")).toBe(false);
    expect(p.allowsRecord(inbox, "org.atgrp.invite", "create")).toBe(true);
    expect(
      p.allowsRpc("org.atgrp.listJoinRequests", "did:web:host#atproto_pds"),
    ).toBe(true);
    // authority "self" is this group, not another.
    const other = { ...members, authority: "did:plc:other" };
    expect(p.allowsRecord(other, "org.atgrp.membership", "update")).toBe(false);
  });

  it("reads space scopes with selectors and management", () => {
    const p = PermissionSet.parse(group, [
      "space:*?collection=*&manage=create&manage=update&manage=delete",
    ]);
    expect(
      p.allowsManage({ type: "*", authority: group, key: "*" }, "create"),
    ).toBe(true);
    expect(p.allowsRecord(meta, "org.atgrp.about", "update")).toBe(true);
    // Writes need a concrete collection.
    expect(p.allowsRecord(meta, "*", "update")).toBe(false);
  });

  it("uses a space type's declared collections when none are given", () => {
    const p = PermissionSet.parse(group, [
      "space:org.atgrp.meta?action=update",
    ]);
    expect(p.allowsRecord(meta, "org.atgrp.config", "update")).toBe(true);
    expect(p.allowsRecord(meta, "org.atgrp.role", "update")).toBe(false);
  });

  it("lets read cover read_self but not the reverse", () => {
    const reader = PermissionSet.parse(group, [
      "space:org.atgrp.meta?action=read",
    ]);
    expect(reader.allowsRecord(meta, "", "read_self")).toBe(true);
    const self = PermissionSet.parse(group, [
      "space:org.atgrp.meta?action=read_self",
    ]);
    expect(self.allowsRecord(meta, "", "read")).toBe(false);
  });

  it("ignores invalid permissions", () => {
    const p = PermissionSet.parse(group, [
      "include:org.atgrp.unknown",
      "space:org.atgrp.meta?action=fly",
      "rpc:*?aud=*",
      "has whitespace",
    ]);
    expect(p.allowsRecord(meta, "org.atgrp.about", "read")).toBe(false);
  });

  it("gives the group account everything", () => {
    const p = PermissionSet.everything();
    expect(p.allowsManage(members, "delete")).toBe(true);
  });
});

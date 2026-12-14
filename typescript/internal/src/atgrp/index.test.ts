import { describe, expect, it } from "vitest";
import {
  access,
  capabilities,
  inboxSpace,
  membersSpace,
  metaSpace,
  readAbout,
  readJoinPolicy,
  readMemberships,
  readRole,
} from "./index";

const group = "did:plc:group";
const admin = readRole({
  rkey: "admin",
  value: {
    displayName: "Admin",
    canAssign: ["*"],
    permissions: [
      "space:*?collection=*&manage=create&manage=update&manage=delete",
      "include:org.atgrp.authManageMembers",
    ],
  },
});
const member = readRole({
  rkey: "member",
  value: { displayName: "Member", default: true },
});
const roles = [admin, member];

describe("atgrp", () => {
  it("names the group's spaces", () => {
    expect(metaSpace(group)).toBe("at:space/did:plc:group/org.atgrp.meta/self");
    expect(membersSpace(group)).toBe(
      "at:space/did:plc:group/org.atgrp.members/self",
    );
    expect(inboxSpace("did:plc:alice")).toBe(
      "at:space/did:plc:alice/org.atgrp.inbox/self",
    );
  });

  it("pairs memberships with confirmations", () => {
    const ms = readMemberships(
      [
        { rkey: "did:plc:alice", value: { roles: ["admin", "member"] } },
        { rkey: "did:plc:bob", value: { roles: ["member"] } },
      ],
      [
        { rkey: "self", repo: "did:plc:alice", value: {} },
        { rkey: "self", repo: "did:plc:carol", value: {} },
      ],
    );
    expect(ms.map((m) => [m.did, m.confirmed])).toEqual([
      ["did:plc:alice", true],
      ["did:plc:bob", false],
    ]);
  });

  it("resolves an admin's capabilities", () => {
    const ms = readMemberships(
      [{ rkey: "did:plc:alice", value: { roles: ["admin", "member"] } }],
      [],
    );
    const a = access(group, "did:plc:alice", ms, roles);
    expect(a.member).toBe(true);
    expect(a.canAssign("member")).toBe(true);
    expect(capabilities(group, a)).toEqual({
      editAbout: true,
      editConfig: true,
      editRoles: true,
      assignRoles: true,
      removeMembers: true,
      invite: true,
      createSpaces: true,
    });
  });

  it("gives a plain member no management", () => {
    const ms = readMemberships(
      [{ rkey: "did:plc:bob", value: { roles: ["member"] } }],
      [],
    );
    const a = access(group, "did:plc:bob", ms, roles);
    expect(a.canAssign("member")).toBe(false);
    expect(Object.values(capabilities(group, a)).some(Boolean)).toBe(false);
  });

  it("treats a non-member and the group account apart", () => {
    expect(access(group, "did:plc:zed", [], roles).member).toBe(false);
    const g = access(group, group, [], roles);
    expect(g.canAssign("anything")).toBe(true);
    expect(capabilities(group, g).editRoles).toBe(true);
  });

  it("defaults an unknown join policy to invite", () => {
    expect(readJoinPolicy({ joinPolicy: "open" })).toBe("open");
    expect(readJoinPolicy({ joinPolicy: "weird" })).toBe("invite");
    expect(readJoinPolicy(undefined)).toBe("invite");
  });
});

describe("readAbout", () => {
  it("reads the avatar's CID from its blob ref", () => {
    const cid = "bafkreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";
    expect(
      readAbout({
        displayName: "Gardeners",
        avatar: { $type: "blob", ref: { $link: cid }, mimeType: "image/png" },
      }),
    ).toEqual({
      displayName: "Gardeners",
      description: null,
      website: null,
      avatarCid: cid,
    });
  });

  it("has no avatar when the record names none, or a malformed one", () => {
    expect(readAbout({ displayName: "G" }).avatarCid).toBeNull();
    expect(readAbout({ displayName: "G", avatar: "x" }).avatarCid).toBeNull();
    expect(readAbout({ avatar: { ref: {} } }).avatarCid).toBeNull();
    expect(readAbout(undefined).avatarCid).toBeNull();
  });
});

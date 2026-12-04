// Test stand-ins for a group: its access (roles and memberships, as
// GroupAccess reads them) and a pear that serves and records space records
// over fakeTransport.

import type { DidString } from "@atproto/syntax";
import { Effect, Layer } from "effect";
import * as atgrp from "internal/atgrp";
import { GroupAccess } from "@/server/group/access";
import type { FakeRequest } from "./fakeTransport";

export const CID =
  "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";

export interface GroupRecords {
  roles: atgrp.ListedRecord[];
  memberships: atgrp.ListedRecord[];
}

// pear's built-in admin and member roles.
export const ADMIN_ROLE: atgrp.ListedRecord = {
  rkey: "admin",
  value: {
    displayName: "Admin",
    canAssign: ["*"],
    permissions: [
      "space:*?collection=*&manage=create&manage=update&manage=delete",
      "include:org.atgrp.authManageAdmin",
    ],
  },
};
export const MEMBER_ROLE: atgrp.ListedRecord = {
  rkey: "member",
  value: { displayName: "Member", default: true },
};

// fakeGroupAccess answers GroupAccess from records, for any group.
export function fakeGroupAccess(records: GroupRecords) {
  const roster = atgrp.readMemberships(records.memberships, []);
  const roles = records.roles.map((r) => atgrp.readRole(r));
  return Layer.succeed(
    GroupAccess,
    GroupAccess.of({
      membership: (_org, did) =>
        Effect.succeed(roster.find((m) => m.did === did)),
      roles: () => Effect.succeed(roles),
      roster: () => Effect.succeed(roster),
      access: (org, did) =>
        Effect.succeed(atgrp.access(org, did, roster, roles)),
    }),
  );
}

// A record pear holds: in a space, in a repo.
export interface HeldRecord {
  space: string;
  repo: string;
  collection: string;
  rkey: string;
  value: Record<string, unknown>;
}

// FakePear serves com.atproto.space getRecord and listRecords from
// `records`, answers writes, and keeps every request. `other` answers
// anything else.
export class FakePear {
  records: HeldRecord[] = [];
  requests: FakeRequest[] = [];
  other: (req: FakeRequest, nsid: string) => Response | undefined = () =>
    undefined;

  hold(record: HeldRecord) {
    this.records.push(record);
    return this;
  }

  nsids() {
    return this.requests.map(nsidOf);
  }

  handle = (req: FakeRequest): Response => {
    this.requests.push(req);
    const url = new URL(req.path, "https://pear.test");
    const nsid = nsidOf(req);
    const q = (k: string) => url.searchParams.get(k);
    const answer = this.other(req, nsid);
    if (answer) return answer;
    const uri = (r: HeldRecord) =>
      `${r.space}/${r.repo}/${r.collection}/${r.rkey}`;
    const value = (r: HeldRecord) => ({ $type: r.collection, ...r.value });
    switch (nsid) {
      case "com.atproto.space.getRecord": {
        const r = this.records.find(
          (r) =>
            r.space === q("space") &&
            r.repo === q("repo") &&
            r.collection === q("collection") &&
            r.rkey === q("rkey"),
        );
        return r
          ? Response.json({ uri: uri(r), cid: CID, value: value(r) })
          : Response.json(
              { error: "RecordNotFound", message: "no record" },
              { status: 400 },
            );
      }
      case "com.atproto.space.listRecords":
        return Response.json({
          records: this.records
            .filter(
              (r) =>
                r.space === q("space") &&
                r.repo === q("repo") &&
                r.collection === q("collection"),
            )
            .map((r) => ({
              uri: uri(r),
              collection: r.collection,
              rkey: r.rkey,
              cid: CID,
              value: value(r),
            })),
        });
      case "com.atproto.space.putRecord":
      case "com.atproto.space.createRecord": {
        const body = JSON.parse(String(req.init.body));
        return Response.json({
          uri: `${body.space}/${body.repo}/${body.collection}/${body.rkey ?? "3kgen"}`,
          cid: CID,
        });
      }
      case "com.atproto.space.deleteRecord":
      case "com.atproto.space.clearRecords":
        return Response.json({});
      default:
        return Response.json(
          { error: "MethodNotImplemented", message: nsid },
          { status: 501 },
        );
    }
  };
}

// groupRecordsOf holds a group's roles and memberships in its members
// space, as written by the group.
export function holdGroup(pear: FakePear, org: DidString, g: GroupRecords) {
  const space = atgrp.membersSpace(org);
  for (const r of g.roles) {
    pear.hold({
      space,
      repo: org,
      collection: atgrp.ROLE_COLLECTION,
      rkey: r.rkey,
      value: r.value,
    });
  }
  for (const m of g.memberships) {
    pear.hold({
      space,
      repo: org,
      collection: atgrp.MEMBERSHIP_COLLECTION,
      rkey: m.rkey,
      value: { createdAt: "2026-12-01T00:00:00.000Z", ...m.value },
    });
  }
  return pear;
}

export const nsidOf = (req: FakeRequest) =>
  new URL(req.path, "https://pear.test").pathname.replace("/xrpc/", "");

export const bodyOf = (req: FakeRequest) =>
  JSON.parse(String(req.init.body)) as Record<string, unknown>;

// The Atmosphere Groups permission sets and space declarations, copied from
// lexicons/org/atgrp (the files pear embeds to evaluate group permissions).
// declarations.test.ts checks they still match.

export interface LexPermission {
  resource: string;
  spaceType?: string;
  authority?: string;
  skey?: string;
  collection?: string[];
  action?: string[];
  manage?: string[];
  lxm?: string[];
  aud?: string;
}

export const PERMISSION_SETS: Record<string, LexPermission[]> = {
  "org.atgrp.authManageAdmin": [
    {
      resource: "space",
      spaceType: "org.atgrp.meta",
      authority: "self",
      skey: "self",
      collection: [
        "org.atgrp.about",
        "org.atgrp.config",
        "com.atproto.label.record",
      ],
      action: ["read", "create", "update", "delete"],
      manage: ["update"],
    },
    {
      resource: "space",
      spaceType: "org.atgrp.members",
      authority: "self",
      skey: "self",
      collection: [
        "org.atgrp.rule",
        "org.atgrp.labeler",
        "org.atgrp.role",
        "org.atgrp.membership",
        "com.atproto.label.record",
      ],
      action: ["read", "create", "update", "delete"],
      manage: ["update"],
    },
    {
      resource: "space",
      spaceType: "org.atgrp.inbox",
      authority: "*",
      skey: "self",
      collection: ["org.atgrp.invite"],
      action: ["read_self", "create", "update", "delete"],
    },
    {
      resource: "rpc",
      aud: "*",
      lxm: [
        "org.atgrp.listJoinRequests",
        "org.atgrp.denyJoinRequest",
        "org.atgrp.mod.querySubjects",
        "org.atgrp.mod.querySubjectHistory",
        "org.atgrp.mod.updateSubject",
      ],
    },
  ],
  "org.atgrp.authManageBasic": [
    {
      resource: "space",
      spaceType: "org.atgrp.meta",
      authority: "self",
      skey: "self",
      collection: ["org.atgrp.about"],
      action: ["read", "create", "update", "delete"],
    },
    {
      resource: "space",
      spaceType: "org.atgrp.members",
      authority: "self",
      skey: "self",
      collection: ["org.atgrp.rule"],
      action: ["read", "create", "update", "delete"],
    },
  ],
  "org.atgrp.authManageMembers": [
    {
      resource: "space",
      spaceType: "org.atgrp.members",
      authority: "self",
      skey: "self",
      collection: ["org.atgrp.membership"],
      action: ["read", "create", "update", "delete"],
    },
    {
      resource: "space",
      spaceType: "org.atgrp.inbox",
      authority: "*",
      skey: "self",
      collection: ["org.atgrp.invite"],
      action: ["read_self", "create", "update", "delete"],
    },
    {
      resource: "rpc",
      aud: "*",
      lxm: ["org.atgrp.listJoinRequests", "org.atgrp.denyJoinRequest"],
    },
  ],
  "org.atgrp.authModerate": [
    {
      resource: "space",
      spaceType: "org.atgrp.meta",
      authority: "self",
      skey: "self",
      collection: ["com.atproto.label.record"],
      action: ["read", "create", "update", "delete"],
    },
    {
      resource: "space",
      spaceType: "org.atgrp.members",
      authority: "self",
      skey: "self",
      collection: ["com.atproto.label.record"],
      action: ["read", "create", "update", "delete"],
    },
    {
      resource: "space",
      spaceType: "org.atgrp.members",
      authority: "self",
      skey: "self",
      collection: ["org.atgrp.membership"],
      action: ["read", "delete"],
    },
    {
      resource: "rpc",
      aud: "*",
      lxm: [
        "org.atgrp.mod.querySubjects",
        "org.atgrp.mod.querySubjectHistory",
        "org.atgrp.mod.updateSubject",
      ],
    },
  ],
  "org.atgrp.authParticipate": [
    {
      resource: "space",
      spaceType: "org.atgrp.meta",
      authority: "*",
      skey: "self",
      action: ["read"],
    },
    {
      resource: "space",
      spaceType: "org.atgrp.members",
      authority: "*",
      skey: "self",
      collection: ["org.atgrp.confirmation"],
      action: ["read", "create", "update", "delete"],
    },
    {
      resource: "space",
      spaceType: "org.atgrp.inbox",
      authority: "self",
      skey: "self",
      action: ["read"],
      manage: ["create"],
    },
    {
      resource: "rpc",
      aud: "*",
      lxm: [
        "org.atgrp.requestJoin",
        "org.atgrp.cancelJoinRequest",
        "org.atgrp.leaveGroup",
        "org.atgrp.mod.submitReport",
        "org.atgrp.mod.submitAppeal",
        "org.atgrp.mod.querySelfHistory",
      ],
    },
  ],
};

export const SPACE_COLLECTIONS: Record<string, string[]> = {
  "org.atgrp.meta": [
    "org.atgrp.about",
    "org.atgrp.config",
    "com.atproto.label.record",
    "com.atproto.space.policy",
  ],
  "org.atgrp.members": [
    "org.atgrp.space",
    "org.atgrp.role",
    "org.atgrp.membership",
    "org.atgrp.confirmation",
    "org.atgrp.rule",
    "org.atgrp.labeler",
    "com.atproto.label.record",
    "com.atproto.space.policy",
  ],
  "org.atgrp.inbox": ["org.atgrp.invite"],
};

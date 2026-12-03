import {
  DrizzleSessionStore,
  DrizzleStateStore,
  clientMetadata as buildClientMetadata,
  createOAuthClient as buildOAuthClient,
} from "internal/oauthClient";
import type { SessionStore } from "@atproto/oauth-client";
import { getDb } from "@/db";

// The app is a plain atproto OAuth client of the Habitat instance. Members
// sign in with their own handle, and the resulting session is stored under
// their DID, so `client.restore(did)` is how every call made on a member's
// behalf gets its credentials.

// Space scopes per proposal 0016 and rpc: scopes for the methods the PDS
// proxies, requested per flow rather than all at sign-in. There is no
// "transition:generic": it grants every repo write and every rpc method.
//
//   - MEMBER_SCOPE, at ordinary sign-in: org.atgrp's participation set (read
//     the group's meta and members, write the member's own confirmation,
//     read and create their inbox), plus the few records a member writes in a
//     group's doc spaces (comments, and their CRDT edits). No other space
//     writes and no space management.
//   - GROUP_SCOPE, only when an admin connects a group, or a member creates
//     one: also writes and manages the group's spaces, since the group's
//     docs, files, apps and membership are written through that session.
//
// Every write names its space type (GROUP_SPACE_TYPES), so the consent screen
// lists the kinds of space the app writes rather than "every space". The PDS
// resolves each type as a lexicon through its NSID authority
// (`_lexicon.atgrp.org`, `_lexicon.habitat.network`,
// `_lexicon.docs.habitat.network`) and refuses sign-in ("Unable to retrieve
// space declarations") when one of them doesn't resolve.
//
// The registered client metadata lists the union (CLIENT_SCOPE): pear refuses
// a request, or a refresh of a session, outside what the client registered.
const READ_SPACES = "space:*?authority=*&action=read";

// A member's own session asks for org.atgrp's published permission set rather
// than listing its parts: it reads the group's about record (meta), its members
// and the member's inbox of invites, writes the member's own confirmation, and
// calls requestJoin and leaveGroup. The PDS resolves the set from the
// org.atgrp lexicon authority (lex.atgrp.org) and shows its title on the
// consent screen. Everything else is read as the group (GROUP_SCOPE).
const MEMBER_GROUP_SET = "include:org.atgrp.authParticipate";

// authParticipate reads the members space only through the member's own
// confirmation collection, but the app reads the member's membership record
// there, and the PDS refuses that read without this scope (`Missing required
// scope "space:org.atgrp.members?authority=*&action=read_self"`).
const MEMBER_MEMBERS_READ_SELF =
  "space:org.atgrp.members?authority=*&action=read_self";

const DOCS_SPACE_TYPE = "network.habitat.docs";
const COMMENTS_SPACE_TYPE = "network.habitat.docs.comments";

// MEMBER_WRITES are the records a member writes under their own DID in a
// group's spaces, by space type. Confirming or leaving a group and accepting
// an invite are covered by MEMBER_GROUP_SET.
export const MEMBER_WRITES: Record<string, string[]> = {
  [COMMENTS_SPACE_TYPE]: [
    "network.habitat.docs.comment",
    "network.habitat.docs.commentReply",
  ],
  // A doc room publishes a member's edits to their own repo as a crdt record
  // whose state is a blob (see DocRoom.flushMember).
  [DOCS_SPACE_TYPE]: ["network.habitat.docs.crdt"],
};

const WRITE_ACTIONS = "action=create&action=update&action=delete";

const MEMBER_WRITE_SCOPES = Object.entries(MEMBER_WRITES).map(
  ([spaceType, collections]) =>
    `space:${spaceType}?authority=*&${collections.map((c) => `collection=${c}`).join("&")}&${WRITE_ACTIONS}`,
);

// GROUP_SPACE_TYPES are the types of the spaces a group session creates and
// writes: org.atgrp's membership spaces, and the app's docs (with their
// comments), files (drop) and deployed apps.
export const GROUP_SPACE_TYPES = [
  "org.atgrp.meta",
  "org.atgrp.members",
  "org.atgrp.inbox",
  DOCS_SPACE_TYPE,
  COMMENTS_SPACE_TYPE,
  "network.habitat.drop",
  "network.habitat.apps",
];

const GROUP_WRITE_SCOPES = GROUP_SPACE_TYPES.map(
  (t) =>
    `space:${t}?authority=*&collection=*&${WRITE_ACTIONS}&manage=create&manage=update&manage=delete`,
);

// The CRDT state a member uploads to their own PDS. A PDS serves
// com.atproto.repo.uploadBlob itself, so it needs a blob: scope for it.
const MEMBER_BLOB_SCOPE = "blob:application/octet-stream";

// RPC_METHODS are the XRPC methods the app calls through the member's PDS,
// which proxies them to the Habitat instance or to a group's host
// (Atproto-Proxy). A PDS only proxies a method the session holds an rpc:
// scope for ("transition:generic" would grant every method at once), and the
// spaces alpha PDS refuses a proxied call without one: `Missing required
// scope "rpc:network.habitat.mcp.listServers?aud=..."`. The audience is any,
// because a group's own host (a did:web that varies) serves the same methods
// as the instance.
const RPC_METHODS = [
  "network.habitat.listConnectedApps",
  "network.habitat.mcp.addServer",
  "network.habitat.mcp.debug",
  "network.habitat.mcp.disconnectServer",
  "network.habitat.mcp.listServers",
  "network.habitat.mcp.removeServer",
  "network.habitat.mcp.search",
  "network.habitat.mcp.startAuthorization",
  "network.habitat.mcp.updateServer",
  "network.habitat.relationship.checkUserRelation",
  "network.habitat.relationship.deleteRelation",
  "network.habitat.relationship.listRelations",
  "network.habitat.relationship.setSpaceRelation",
  "network.habitat.relationship.setUserRelation",
  "org.atgrp.leaveGroup",
  "org.atgrp.requestJoin",
];

const RPC_SCOPES = RPC_METHODS.map((m) => `rpc:${m}?aud=*`);

export const MEMBER_SCOPE = [
  "atproto",
  ...RPC_SCOPES,
  MEMBER_GROUP_SET,
  MEMBER_MEMBERS_READ_SELF,
  MEMBER_BLOB_SCOPE,
  ...MEMBER_WRITE_SCOPES,
].join(" ");

export const GROUP_SCOPE = [
  "atproto",
  ...RPC_SCOPES,
  READ_SPACES,
  ...GROUP_WRITE_SCOPES,
].join(" ");

export const CLIENT_SCOPE = [
  ...new Set([...MEMBER_SCOPE.split(" "), ...GROUP_SCOPE.split(" ")]),
].join(" ");

// scopeFor is the scope a sign-in flow asks for.
export function scopeFor(kind: "member" | "org" | "create") {
  return kind === "member" ? MEMBER_SCOPE : GROUP_SCOPE;
}

export function clientMetadata(baseUrl: string) {
  return buildClientMetadata({
    baseUrl,
    name: "Habitat",
    scope: CLIENT_SCOPE,
  });
}

// createOAuthClient is the app's OAuth client. Its sessions are members'
// own and each group's one session, which an admin connected (pear limits
// it to that admin's roles) and the app uses on every member's behalf after
// checking their roles itself (see requireCan).
//
// sessionStore replaces the client's store of sessions in D1 (a SessionHost
// passes one that reads each session once per call, see sessionHost.ts).
export function createOAuthClient(env: Env, sessionStore?: SessionStore) {
  const db = getDb(env);
  return buildOAuthClient({
    clientMetadata: clientMetadata(env.APP_BASE_URL),
    stateStore: new DrizzleStateStore(db, env.APP_CREDENTIALS_KEY),
    sessionStore:
      sessionStore ?? new DrizzleSessionStore(db, env.APP_CREDENTIALS_KEY),
    habitatUrl: env.APP_HABITAT_URL,
    directIdentity: env.APP_HANDLE_RESOLVER
      ? {
          handleResolver: env.APP_HANDLE_RESOLVER,
          plcDirectoryUrl: env.APP_PLC_URL || undefined,
        }
      : undefined,
  });
}

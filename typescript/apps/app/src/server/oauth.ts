import {
  DrizzleSessionStore,
  DrizzleStateStore,
  clientMetadata as buildClientMetadata,
  createOAuthClient as buildOAuthClient,
} from "internal/oauthClient";
import { getDb } from "@/db";
import { managerNamespace } from "./sessions";

// The app is a plain atproto OAuth client of the Habitat instance. Members
// sign in with their own handle, and the resulting session is stored under
// their DID, so `client.restore(did)` is how every call made on a member's
// behalf gets its credentials.

// Space scopes per proposal 0016 and rpc: scopes for the methods the PDS
// proxies, requested per flow rather than all at sign-in. There is no
// "transition:generic": it grants every repo write and every rpc method.
//
//   - MEMBER_SCOPE, at ordinary sign-in: read the group membership spaces
//     (meta, members, inbox), not every space, plus the few records a member writes under their
//     own DID (confirming or leaving a group, accepting an invite, their
//     member profile, comments) and creating their own inbox and comments
//     spaces. No update or delete of spaces.
//   - GROUP_SCOPE, only when a member connects or manages a group, or creates
//     one: also writes any collection and manages spaces, since the group's
//     docs, files, apps and relations are written through that session.
//
// The registered client metadata lists the union (CLIENT_SCOPE): pear refuses
// a request, or a refresh of a session, outside what the client registered.
// Space types stay wildcards: the spaces alpha PDS refuses sign-in ("Unable to
// retrieve space declarations") when a scope names space types.
const READ_SPACES = "space:*?authority=*&action=read";

// A member's own session only reads the space types that make up group
// membership: the group's about record (meta), its members and the member's
// inbox of invites. Naming them keeps the PDS consent screen from saying "every
// private space you're in". Everything else is read as the group (GROUP_SCOPE).
const MEMBER_READ_SPACES = [
  "org.atgrp.meta",
  "org.atgrp.members",
  "org.atgrp.inbox",
].map((t) => `space:${t}?authority=*&action=read`);

export const MEMBER_WRITE_COLLECTIONS = [
  "org.atgrp.confirmation",
  "community.opensocial.acceptance",
  "community.opensocial.memberProfile",
  "network.habitat.docs.comment",
  "network.habitat.docs.commentReply",
  // A doc room publishes a member's edits to their own repo as a crdt record
  // whose state is a blob (see DocRoom.flushMember).
  "network.habitat.docs.crdt",
];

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
  "network.habitat.opensocial.getProfiles",
  "network.habitat.relationship.checkUserRelation",
  "network.habitat.relationship.deleteRelation",
  "network.habitat.relationship.listRelations",
  "network.habitat.relationship.setSpaceRelation",
  "network.habitat.relationship.setUserRelation",
  "community.opensocial.assignRoles",
  "community.opensocial.createInvite",
  "community.opensocial.createSpace",
  "community.opensocial.deleteRole",
  "community.opensocial.ejectMember",
  "community.opensocial.listInvites",
  "community.opensocial.listPendingInvites",
  "community.opensocial.putRole",
  "community.opensocial.requestJoin",
  "community.opensocial.revokeInvite",
  "community.opensocial.updatePermissions",
  "community.opensocial.updateProfile",
  "org.atgrp.leaveGroup",
  "org.atgrp.requestJoin",
];

const RPC_SCOPES = RPC_METHODS.map((m) => `rpc:${m}?aud=*`);

export const MEMBER_SCOPE = [
  "atproto",
  ...RPC_SCOPES,
  ...MEMBER_READ_SPACES,
  MEMBER_BLOB_SCOPE,
  `space:*?authority=*&${MEMBER_WRITE_COLLECTIONS.map((c) => `collection=${c}`).join("&")}&action=create&action=update&action=delete&manage=create`,
].join(" ");

export const GROUP_SCOPE = [
  "atproto",
  ...RPC_SCOPES,
  READ_SPACES,
  "space:*?authority=*&collection=*&manage=create&manage=update&manage=delete",
].join(" ");

export const CLIENT_SCOPE = [
  ...new Set([...MEMBER_SCOPE.split(" "), ...GROUP_SCOPE.split(" ")]),
].join(" ");

// scopeFor is the scope a sign-in flow asks for.
export function scopeFor(kind: "member" | "org" | "manage" | "create") {
  return kind === "member" ? MEMBER_SCOPE : GROUP_SCOPE;
}

export function clientMetadata(baseUrl: string) {
  return buildClientMetadata({
    baseUrl,
    name: "Habitat",
    scope: CLIENT_SCOPE,
  });
}

// createOAuthClient is the app's OAuth client. With a manager, its sessions
// are the group sessions that member authorized: an org.atgrp group signs
// in through one of its members, and pear limits each such session to what
// that member's roles allow, so the app keeps one per member beside the
// group's own (the one an admin connected for background work).
export function createOAuthClient(env: Env, manager?: string) {
  const db = getDb(env);
  return buildOAuthClient({
    clientMetadata: clientMetadata(env.APP_BASE_URL),
    stateStore: new DrizzleStateStore(db, env.APP_CREDENTIALS_KEY),
    sessionStore: new DrizzleSessionStore(
      db,
      env.APP_CREDENTIALS_KEY,
      manager ? managerNamespace(manager) : undefined,
    ),
    habitatUrl: env.APP_HABITAT_URL,
    directIdentity: env.APP_HANDLE_RESOLVER
      ? {
          handleResolver: env.APP_HANDLE_RESOLVER,
          plcDirectoryUrl: env.APP_PLC_URL || undefined,
        }
      : undefined,
  });
}

// resolveIdentity looks a handle or DID up the way sign-in does (see
// createOAuthClient), so a handle the member types to invite someone resolves
// through the same resolver that signs them in.
export async function resolveIdentity(env: Env, identifier: string) {
  return createOAuthClient(env).identityResolver.resolve(identifier);
}

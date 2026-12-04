import type { CallbackOptions } from "@atproto/oauth-client";
import {
  CALLBACK_PATH,
  DrizzleSessionStore,
  DrizzleStateStore,
  clientMetadata as buildClientMetadata,
  createOAuthClient as buildOAuthClient,
  trimTrailingSlashes,
} from "internal/oauthClient";
import { getDb } from "@/db";

// The app is a plain atproto OAuth client of the Habitat instance. Members
// sign in with their own handle, and the resulting session is stored under
// their DID, so `client.restore(did)` is how every call made on a member's
// behalf gets its credentials.

// Space scopes per proposal 0016 and rpc: scopes for the methods the PDS
// proxies, requested per flow rather than all at sign-in. There is no
// "transition:generic": it grants every repo write and every rpc method.
//
// Habitat's own permissions (network.habitat.*) come from two published
// permission sets rather than a list of scopes, the same way org.atgrp's do:
//
//   - MEMBER_SCOPE, at ordinary sign-in: org.atgrp's participation set (read
//     the group's meta and members, write the member's own confirmation,
//     read and create their inbox) and Habitat's member set
//     (network.habitat.authMember: Habitat's methods, plus the few records a
//     member writes in a group's doc spaces, comments and their CRDT edits).
//     No other space writes and no space management.
//   - GROUP_SCOPE, only when an admin connects a group, or a member creates
//     one: Habitat's group set (network.habitat.authGroup: Habitat's methods,
//     and writing and managing the group's docs, comments, files and apps),
//     plus org.atgrp's membership spaces, since the group's membership is
//     written through that session.
//
// The PDS resolves each set, and each space type named outside one, as a
// lexicon through its NSID authority (`_lexicon.atgrp.org`,
// `_lexicon.habitat.network`, `_lexicon.docs.habitat.network`), shows a set's
// title on the consent screen, and refuses sign-in when one doesn't resolve
// ("Unable to retrieve space declarations"). Pear, the host of a group's
// account, expands the sets from the copies bundled with it (lexicons/).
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

// Habitat's permission sets (lexicons/network/habitat/auth*.json). Both grant
// the network.habitat.* XRPC methods the app calls through the member's PDS,
// which proxies them to the Habitat instance or to a group's host
// (Atproto-Proxy), with any audience, since a group's own host (a did:web
// that varies) serves the same methods as the instance. A new method or space
// type the app needs goes in the set, which must then be published again.
const MEMBER_HABITAT_SET = "include:network.habitat.authMember";
const GROUP_HABITAT_SET = "include:network.habitat.authGroup";

// The CRDT state a member uploads to their own PDS. A PDS serves
// com.atproto.repo.uploadBlob itself, so it needs a blob: scope for it (a
// permission set can't hold one).
const MEMBER_BLOB_SCOPE = "blob:application/octet-stream";

const WRITE_ACTIONS = "action=create&action=update&action=delete";

// ATGRP_SPACE_TYPES are org.atgrp's membership spaces, which a group session
// creates and writes. They are outside Habitat's namespace, so Habitat's set
// can't name them.
const ATGRP_SPACE_TYPES = [
  "org.atgrp.meta",
  "org.atgrp.members",
  "org.atgrp.inbox",
];

const ATGRP_WRITE_SCOPES = ATGRP_SPACE_TYPES.map(
  (t) =>
    `space:${t}?authority=*&collection=*&${WRITE_ACTIONS}&manage=create&manage=update&manage=delete`,
);

// org.atgrp methods the group session calls through the PDS. A member's own
// session gets them from MEMBER_GROUP_SET.
const ATGRP_RPC_SCOPES = ["org.atgrp.leaveGroup", "org.atgrp.requestJoin"].map(
  (m) => `rpc:${m}?aud=*`,
);

export const MEMBER_SCOPE = [
  "atproto",
  MEMBER_HABITAT_SET,
  MEMBER_GROUP_SET,
  MEMBER_MEMBERS_READ_SELF,
  MEMBER_BLOB_SCOPE,
].join(" ");

export const GROUP_SCOPE = [
  "atproto",
  GROUP_HABITAT_SET,
  ...ATGRP_RPC_SCOPES,
  READ_SPACES,
  ...ATGRP_WRITE_SCOPES,
].join(" ");

export const CLIENT_SCOPE = [
  ...new Set([...MEMBER_SCOPE.split(" "), ...GROUP_SCOPE.split(" ")]),
].join(" ");

// FLOWS are the app's sign-in flows. Each returns to its own redirect URI,
// so the route a callback lands on says which flow finished:
//
//   - member: a member signing in, as themselves.
//   - connect: an admin connecting a group, whose session the app keeps as
//     the group's own (see startGroupConnect in fns/auth.ts).
//   - create: a member creating an org.atgrp group (prompt=create); the new
//     group's session is kept the same way.
//
// The client metadata registers every path, and the OAuth client refuses a
// redirect URI it doesn't list. A code is bound to the redirect URI it was
// issued for (the PDS checks the token request names the same one), so a
// callback can't be finished at another flow's route. Members keep
// CALLBACK_PATH, the first registered, which is where sign-ins started before
// these routes existed return.
export const FLOWS = {
  member: { path: CALLBACK_PATH, scope: MEMBER_SCOPE },
  connect: { path: "/oauth/connect/callback", scope: GROUP_SCOPE },
  create: { path: "/oauth/create/callback", scope: GROUP_SCOPE },
} as const;

export type OAuthFlow = keyof typeof FLOWS;

export type RedirectUri = NonNullable<CallbackOptions["redirect_uri"]>;

// redirectUri is where flow returns to on the app at baseUrl. The cast is
// the type's alone: baseUrl is the app's own origin, the same one the client
// metadata registers the paths under.
export function redirectUri(baseUrl: string, flow: OAuthFlow): RedirectUri {
  return `${trimTrailingSlashes(baseUrl)}${FLOWS[flow].path}` as RedirectUri;
}

export function clientMetadata(baseUrl: string) {
  return buildClientMetadata({
    baseUrl,
    name: "Habitat",
    scope: CLIENT_SCOPE,
    callbackPaths: [FLOWS.member.path, FLOWS.connect.path, FLOWS.create.path],
  });
}

// createOAuthClient is the app's OAuth client. Its sessions are members'
// own and each group's one session, which an admin connected (pear limits
// it to that admin's roles) and the app uses on every member's behalf after
// checking their roles itself (see requireCan).
export function createOAuthClient(env: Env) {
  const db = getDb(env);
  return buildOAuthClient({
    clientMetadata: clientMetadata(env.APP_BASE_URL),
    stateStore: new DrizzleStateStore(db, env.APP_CREDENTIALS_KEY),
    sessionStore: new DrizzleSessionStore(db, env.APP_CREDENTIALS_KEY),
    habitatUrl: env.APP_HABITAT_URL,
    directIdentity: env.APP_HANDLE_RESOLVER
      ? {
          handleResolver: env.APP_HANDLE_RESOLVER,
          plcDirectoryUrl: env.APP_PLC_URL || undefined,
        }
      : undefined,
  });
}

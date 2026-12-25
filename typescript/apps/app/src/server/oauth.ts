import {
  DrizzleSessionStore,
  DrizzleStateStore,
  clientMetadata as buildClientMetadata,
  createOAuthClient as buildOAuthClient,
} from "internal/oauthClient";
import type {
  OAuthClientMetadataInput,
  SessionStore,
} from "@atproto/oauth-client";
import type { DidString } from "@atproto/syntax";
import { getDb } from "@/db";
import {
  connectorClientScope,
  connectorSpec,
  type ConnectorId,
} from "@/server/connectors/catalog";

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

// CLIENT_SCOPE is every scope the client may ask for, which its registered
// metadata lists. Nothing of the connectors is in it: each is a client of its
// own (connectorClientMetadata).
const CLIENT_SCOPE = [
  ...new Set([...MEMBER_SCOPE.split(" "), ...GROUP_SCOPE.split(" ")]),
].join(" ");

// OAuthAppState rides through the OAuth round-trip in the `state` param and
// tells /oauth/callback which flow just finished: a member signing in, or
// an admin connecting a group (see startGroupConnect in fns/auth.ts).
// "create" is a member creating an org.atgrp group (prompt=create), whose
// session the app keeps as the group's own. "connector" is an admin setting
// up one connector for a group, as the connector's own client (see
// connectors/setup.ts).
export type OAuthAppState =
  | { kind: "member" }
  | { kind: "org"; orgDid: string; memberDid: DidString }
  | { kind: "create"; memberDid: DidString }
  | {
      kind: "connector";
      connector: ConnectorId;
      orgDid: string;
      memberDid: DidString;
    };

// AppFlow is a flow of the app's own client.
export type AppFlow = Exclude<OAuthAppState, { kind: "connector" }>;

// scopeFor is the scope a flow of the app's own client asks for.
export function scopeFor(kind: AppFlow["kind"]): string {
  return kind === "member" ? MEMBER_SCOPE : GROUP_SCOPE;
}

type BaseUrl = Pick<Env, "APP_BASE_URL">;

export function clientMetadata(env: BaseUrl) {
  return buildClientMetadata({
    baseUrl: env.APP_BASE_URL,
    name: "Habitat",
    scope: CLIENT_SCOPE,
  });
}

// connectorClientMetadata describes a connector's own OAuth client, apart
// from the app's: one per connector, whether or not the deployment runs it,
// since pear reads it again to refresh a session of the connector's.
export function connectorClientMetadata(
  env: BaseUrl,
  id: ConnectorId,
): OAuthClientMetadataInput {
  const spec = connectorSpec(id);
  return buildClientMetadata({
    baseUrl: env.APP_BASE_URL,
    name: `Habitat ${spec.name} connector`,
    scope: connectorClientScope(spec),
    path: `/oauth/connectors/${id}/client-metadata.json`,
  });
}

// connectorSessions holds a connector's sessions, one per group, apart from
// the app's and every other connector's.
export function connectorSessions(
  env: Env,
  id: ConnectorId,
): DrizzleSessionStore {
  return new DrizzleSessionStore(
    getDb(env),
    env.APP_CREDENTIALS_KEY,
    `connector:${id}`,
  );
}

// createOAuthClient is the app's OAuth client. Its sessions are members'
// own and each group's one session, which an admin connected (pear limits
// it to that admin's roles) and the app uses on every member's behalf after
// checking their roles itself (see requireCan).
export function createOAuthClient(
  env: Env,
  sessionStore: SessionStore = new DrizzleSessionStore(
    getDb(env),
    env.APP_CREDENTIALS_KEY,
  ),
) {
  return oauthClient(env, clientMetadata(env), sessionStore);
}

// createConnectorOAuthClient is a connector's OAuth client.
export function createConnectorOAuthClient(
  env: Env,
  id: ConnectorId,
  sessionStore: SessionStore = connectorSessions(env, id),
) {
  return oauthClient(env, connectorClientMetadata(env, id), sessionStore);
}

// withLoginHint names the signed-in member on the authorize URL, so pear's
// create-group and group sign-in pages fill them in as the one signing in
// instead of asking for their handle again. The OAuth client can't put it
// in the pushed request: it sets login_hint only from the account it
// resolved, which is the group for a connect, and a group create starts
// from pear's URL because the group doesn't exist yet. pear still signs the
// member in as themselves.
export function withLoginHint(redirectUrl: string, did: string): string {
  const url = new URL(redirectUrl);
  url.searchParams.set("login_hint", did);
  return url.toString();
}

function oauthClient(
  env: Env,
  metadata: OAuthClientMetadataInput,
  sessionStore: SessionStore,
) {
  return buildOAuthClient({
    clientMetadata: metadata,
    stateStore: new DrizzleStateStore(getDb(env), env.APP_CREDENTIALS_KEY),
    sessionStore,
    habitatUrl: env.APP_HABITAT_URL,
    directIdentity: env.APP_HANDLE_RESOLVER
      ? {
          handleResolver: env.APP_HANDLE_RESOLVER,
          plcDirectoryUrl: env.APP_PLC_URL || undefined,
        }
      : undefined,
  });
}

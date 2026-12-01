import {
  DrizzleSessionStore,
  DrizzleStateStore,
  clientMetadata as buildClientMetadata,
  createOAuthClient as buildOAuthClient,
} from "internal/oauthClient";
import { getDb } from "@/db";

// The app is a plain atproto OAuth client of the Habitat instance. Members
// sign in with their own handle, and the resulting session is stored under
// their DID, so `client.restore(did)` is how every call made on a member's
// behalf gets its credentials.

// Space scopes per proposal 0016. Pear, not the app, holds the member's PDS
// session (it asks the PDS for "atproto transition:generic" itself), so the app
// asks pear only for the space grants it uses and never for
// "transition:generic". Scopes are requested per flow rather than all at
// sign-in:
//
//   - MEMBER_SCOPE, at ordinary sign-in: read every space (groups, docs, the
//     stream and blob reads), plus the few records a member writes under their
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

export const MEMBER_WRITE_COLLECTIONS = [
  "org.atgrp.confirmation",
  "community.opensocial.acceptance",
  "community.opensocial.memberProfile",
  "network.habitat.docs.comment",
  "network.habitat.docs.commentReply",
];

export const MEMBER_SCOPE = [
  "atproto",
  READ_SPACES,
  `space:*?authority=*&${MEMBER_WRITE_COLLECTIONS.map((c) => `collection=${c}`).join("&")}&action=create&action=update&action=delete&manage=create`,
].join(" ");

export const GROUP_SCOPE = [
  "atproto",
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

// sessionStore is where the sessions of manager (or the default ones) are
// kept.
export function sessionStore(env: Env, manager?: string) {
  return new DrizzleSessionStore(
    getDb(env),
    env.APP_CREDENTIALS_KEY,
    manager ? managerNamespace(manager) : undefined,
  );
}

// createOAuthClient is the app's OAuth client. With a manager, its sessions
// are the group sessions that member authorized: an org.atgrp group signs
// in through one of its members, and pear limits each such session to what
// that member's roles allow, so the app keeps one per member beside the
// group's own (the one an admin connected for background work).
//
// Refreshing a session is delegated to its SessionRefresher Durable Object
// (see sessionRefresher.ts), so one refresh of it runs at a time across every
// isolate. The refresher builds its own client with delegate: false.
export function createOAuthClient(
  env: Env,
  manager?: string,
  { delegate = true }: { delegate?: boolean } = {},
) {
  const db = getDb(env);
  return buildOAuthClient({
    clientMetadata: clientMetadata(env.APP_BASE_URL),
    stateStore: new DrizzleStateStore(db, env.APP_CREDENTIALS_KEY),
    sessionStore: sessionStore(env, manager),
    habitatUrl: env.APP_HABITAT_URL,
    directIdentity: env.APP_HANDLE_RESOLVER
      ? {
          handleResolver: env.APP_HANDLE_RESOLVER,
          plcDirectoryUrl: env.APP_PLC_URL || undefined,
        }
      : undefined,
    refreshSession:
      delegate && env.SESSION_REFRESHER
        ? (did) => refreshSession(env, did, manager)
        : undefined,
  });
}

// refreshSession has did's SessionRefresher refresh its session (of
// manager's, if given) when it's about to expire.
export function refreshSession(env: Env, did: string, manager?: string) {
  const name = `${manager ? managerNamespace(manager) : ""}|${did}`;
  return env.SESSION_REFRESHER.get(
    env.SESSION_REFRESHER.idFromName(name),
  ).refresh(did, manager ?? null);
}

// resolveIdentity looks a handle or DID up the way sign-in does (see
// createOAuthClient), so a handle the member types to invite someone resolves
// through the same resolver that signs them in.
export async function resolveIdentity(env: Env, identifier: string) {
  return createOAuthClient(env).identityResolver.resolve(identifier);
}

// managerNamespace is where the group sessions a member authorized are kept.
export function managerNamespace(member: string): string {
  return `manage:${member}`;
}

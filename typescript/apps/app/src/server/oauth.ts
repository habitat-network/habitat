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

// Space scopes per proposal 0016: members read every space (they list their
// groups and read their records; the stream and blob reads cover doc and file spaces), and
// the app creates and writes the spaces it manages: docs, their comments, and
// uploaded files. The write grant is for any space type rather than just those
// three, the same grant as the web client's MANAGE_SPACES_SCOPE: the spaces
// alpha PDS refuses sign-in ("Unable to retrieve space declarations") when
// the scope names those space types.
export const OAUTH_SCOPE = [
  "atproto",
  "transition:generic",
  "space:*?authority=*&action=read",
  "space:*?authority=*&collection=*&manage=create&manage=update&manage=delete",
].join(" ");

export function clientMetadata(baseUrl: string) {
  return buildClientMetadata({
    baseUrl,
    name: "Habitat",
    scope: OAUTH_SCOPE,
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

// managerNamespace is where the group sessions a member authorized are kept.
export function managerNamespace(member: string): string {
  return `manage:${member}`;
}

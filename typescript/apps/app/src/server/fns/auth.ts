import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { upsertConnectedOrg } from "@/db";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import { refreshMemberships } from "@/server/group/gate";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import {
  AppEnv,
  CurrentSession,
  currentMember,
  query,
  OAuth,
  messageOf,
} from "@/server/effect/services";
import { confirm, ensureInbox } from "@/server/group/writes";
import { requireGroupAdmin } from "@/server/group/access";
import { readGroupProfile } from "@/server/group/profile";
import { EMAIL_DOMAIN_NOT_FOUND_MESSAGE } from "internal";
import { scopeFor, type OAuthAppState } from "@/server/oauth";
import { GroupHosts } from "@/server/hosts/groupHosts";
import {
  previousGroupSession,
  settleGroupSession,
  startConnectors,
} from "@/server/connectors/setup";

// Sign-in, sign-out, and connecting a group. The app is a plain atproto
// OAuth client of the Habitat instance: members sign in with their handle
// (or work email), and an admin connects a group by running the same flow
// with the group's DID, which pear routes through its admin approval. Both
// sessions are stored in D1 under their DID.

// authorize begins an OAuth flow for loginHint, returning the URL the
// browser should go to next.
const authorize = Effect.fn("authorize")(function* (
  loginHint: string,
  state: OAuthAppState,
  prompt?: "create",
) {
  const oauth = yield* OAuth;
  const env = yield* AppEnv;
  const url = yield* Effect.tryPromise({
    try: () =>
      oauth.authorize(loginHint, {
        scope: scopeFor(state.kind, env),
        state: JSON.stringify(state),
        prompt,
      }),
    catch: (cause) =>
      new BadRequest({
        message:
          loginHint.includes("@") && isDidNotFound(cause)
            ? EMAIL_DOMAIN_NOT_FOUND_MESSAGE
            : `Couldn't start sign-in for ${loginHint}: ${messageOf(cause)}`,
      }),
  });
  return { redirectUrl: url.toString() };
});

// isDidNotFound reports whether the identity resolver said a work email's
// domain isn't mapped to any group.
function isDidNotFound(err: unknown): boolean {
  for (let e = err; e instanceof Error; e = e.cause) {
    if ((e as { xrpcError?: unknown }).xrpcError === "DidNotFound") return true;
  }
  return false;
}

export const startLogin = createServerFn({ method: "POST" })
  .validator(Schema.decodeUnknownSync(Schema.Struct({ handle: Schema.String })))
  .handler(({ data }) =>
    runEffect(
      "auth.startLogin",
      authorize(data.handle.trim(), { kind: "member" }),
    ),
  );

// startGroupConnect begins the OAuth flow for the group's one session,
// which only an admin may: the session serves every member (the app checks
// each one's roles before writing for them, see groupAuthz.ts), and pear
// narrows it to the roles of the member who authorizes it.
// pear asks the admin to approve it, then redirects back to /oauth/callback.
// The session also carries the connectors' credential scopes, which pear
// narrows the same way and lets the admin pick or connect the connections
// for (src/server/connectors/setup.ts). returnTo "connectors" comes back to
// the connectors page.
export const startGroupConnect = createServerFn({ method: "POST" })
  .validator(
    orgInput({ returnTo: Schema.optional(Schema.Literal("connectors")) }),
  )
  .handler(
    orgFn("auth.startGroupConnect", function* ({ did, org }, data) {
      yield* requireGroupAdmin(
        did,
        org,
        "Only an admin of this group can connect it. Ask an admin to connect it.",
      );
      const { redirectUrl } = yield* authorize(org, {
        kind: "org",
        orgDid: org,
        memberDid: did,
        returnTo: data.returnTo,
      });
      return { redirectUrl: withLoginHint(redirectUrl, did) };
    }),
  );

// startCreateGroup begins creating an org.atgrp group: pear's create-group
// page asks for the group's name and handle, signs the member in, creates
// the group with them as its admin, and redirects back to /oauth/callback
// with a session for the group.
export const startCreateGroup = createServerFn({ method: "POST" }).handler(() =>
  runEffect(
    "auth.startCreateGroup",
    Effect.gen(function* () {
      const did = yield* currentMember;
      const env = yield* AppEnv;
      const { redirectUrl } = yield* authorize(
        env.APP_HABITAT_URL,
        { kind: "create", memberDid: did },
        "create",
      );
      return { redirectUrl: withLoginHint(redirectUrl, did) };
    }),
  ),
);

// withLoginHint names the signed-in member on the authorize URL, so pear's
// create-group and group sign-in pages fill them in as the one signing in
// instead of asking for their handle again. The OAuth client can't put it
// in the pushed request: it sets login_hint only from the account it
// resolved, which is the group for a connect, and a group create starts
// from pear's URL because the group doesn't exist yet. pear still signs the
// member in as themselves.
function withLoginHint(redirectUrl: string, did: string): string {
  const url = new URL(redirectUrl);
  url.searchParams.set("login_hint", did);
  return url.toString();
}

// OAuthRedirect is a route completeOAuth sends the browser to, typed so
// the callback can pass it straight to `redirect`. TanStack's own ToOptions
// won't do: its fields also take updater functions, which a server
// function can't return.
export type OAuthRedirect =
  | { to: "/" | "/login" }
  | { to: "/g/$org"; params: { org: string } }
  | {
      to: "/g/$org/connectors";
      params: { org: string };
      search: ConnectorsNotice;
    };

// ConnectorsNotice is what the connectors page tells the admin after they
// authorized the group: the connectors the new session couldn't run, which
// kept the previous session (kept), or which are still not running
// (missing). Each is a comma-separated list of connector IDs.
export interface ConnectorsNotice {
  kept?: string;
  missing?: string;
}

// completeOAuth finishes whichever flow just redirected back to
// /oauth/callback and says where to send the browser next.
//
// - A member sign-in sets the session cookie and remembers their groups.
// - A group connect checks the session that came back really is the
//   group's, and that the member who started it is still the one signed in,
//   then records the group as connected and starts the connectors its
//   session grants. A session that runs fewer connectors than the one it
//   replaced doesn't replace it (src/server/connectors/setup.ts).
// - A manage connect checks the same, and keeps the session as the one that
//   member manages the group with.
// - A group create keeps the new group's session as its own, which its
//   creator also manages it with, and confirms the creator's membership.
//
// A connected group's stream starts at once: best-effort, since a hiccup
// there shouldn't fail the connect (the cron run starts it anyway).
export const completeOAuth = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({ params: Schema.Record(Schema.String, Schema.String) }),
    ),
  )
  .handler(({ data }): Promise<OAuthRedirect> =>
    runEffect(
      "auth.completeOAuth",
      Effect.gen(function* () {
        const session = yield* CurrentSession;
        const oauth = yield* OAuth;
        // Read before the callback stores the new session over it.
        const previous = yield* previousGroupSession(data.params);
        const { session: oauthSession, state } = yield* Effect.tryPromise({
          try: () => oauth.callback(new URLSearchParams(data.params)),
          catch: (cause) =>
            new BadRequest({ message: `Sign-in failed: ${messageOf(cause)}` }),
        });
        const appState: OAuthAppState = state
          ? (JSON.parse(state) as OAuthAppState)
          : { kind: "member" };

        if (appState.kind === "member") {
          yield* session.update({ did: oauthSession.did });
          yield* refreshMemberships().pipe(
            Effect.catch((e) => Effect.logWarning("listing groups failed", e)),
          );
          // Groups write their invites into the member's inbox, so it has
          // to exist before anyone can invite them.
          yield* ensureInbox(oauthSession.did).pipe(
            Effect.catch((e) => Effect.logWarning("creating inbox failed", e)),
          );
          yield* Effect.logInfo("member signed in", { did: oauthSession.did });
          return { to: "/" };
        }

        if (session.data.did !== appState.memberDid) return { to: "/login" };
        if (appState.kind === "create") {
          const org = oauthSession.did;
          yield* connectOrg(org, appState.memberDid);
          // The creator's confirmation puts the group on their own list.
          yield* confirm(appState.memberDid, org);
          yield* refreshMemberships().pipe(
            Effect.catch((e) => Effect.logWarning("listing groups failed", e)),
          );
          yield* Effect.logInfo("created group", {
            org,
            by: appState.memberDid,
          });
          return { to: "/g/$org", params: { org } };
        }
        if (oauthSession.did !== appState.orgDid) {
          return yield* new Forbidden({
            message:
              "You signed in as a different identity than the group being connected",
          });
        }
        const org = oauthSession.did;
        const kept = yield* settleGroupSession(org, previous);
        yield* connectOrg(org, appState.memberDid);
        yield* Effect.logInfo("group connected", {
          org,
          by: appState.memberDid,
          kept,
        });
        // Best-effort, like following the stream: the connectors page shows
        // each connector's state and can start them again.
        const states = yield* startConnectors(org).pipe(
          Effect.catch((e) =>
            Effect.logWarning("starting connectors failed", e).pipe(
              Effect.as(undefined),
            ),
          ),
        );
        if (appState.returnTo !== "connectors" && kept.length === 0) {
          return { to: "/g/$org", params: { org } };
        }
        const missing = (states ?? [])
          .filter((c) => c.status !== "running")
          .map((c) => c.id);
        return {
          to: "/g/$org/connectors",
          params: { org },
          search: {
            ...(kept.length ? { kept: kept.join(",") } : {}),
            ...(missing.length ? { missing: missing.join(",") } : {}),
          },
        };
      }),
    ),
  );

// connectOrg records that the app holds org's own session, made through
// member, and starts following the group's stream: it replays every record
// the group can read into D1, then follows it live. Following is
// best-effort, since a hiccup there shouldn't fail the connect (the cron
// run starts it anyway).
const connectOrg = Effect.fn("connectOrg")(function* (
  org: string,
  member: string,
) {
  const hosts = yield* GroupHosts;
  const profile = yield* readGroupProfile(org as DidString, org as DidString);
  yield* query((db) =>
    upsertConnectedOrg(db, {
      orgDid: org,
      name: profile.name ?? org,
      connectedBy: member,
    }),
  );
  yield* hosts.touch(org as DidString);
});

export interface Member {
  did: string;
  handle: string | null;
}

// getMember returns the signed-in member, redirecting to /login if none.
export const getMember = createServerFn({ method: "GET" }).handler(() =>
  runEffect(
    "auth.getMember",
    Effect.gen(function* () {
      const did = yield* currentMember;
      const handle = yield* resolveHandle(did);
      return { did, handle } satisfies Member;
    }),
  ),
);

export const signOut = createServerFn({ method: "POST" }).handler(() =>
  runEffect(
    "auth.signOut",
    Effect.gen(function* () {
      const session = yield* CurrentSession;
      const did = session.data.did;
      yield* session.clear;
      if (!did) return;
      // Best-effort: forget the member's tokens too. Group sessions are left
      // alone: they belong to the group, not to whoever connected it.
      const oauth = yield* OAuth;
      yield* Effect.tryPromise(() => oauth.revoke(did)).pipe(
        Effect.catch((e) =>
          Effect.logWarning("revoking member session failed", e),
        ),
      );
    }),
  ),
);

// resolveHandle looks up a DID's handle for display, with the resolver sign-in
// uses (OAuth's). Null if it can't be resolved.
const resolveHandle = Effect.fn("resolveHandle")(function* (did: string) {
  const oauth = yield* OAuth;
  return yield* Effect.tryPromise(() =>
    oauth.identityResolver.resolve(did),
  ).pipe(
    Effect.map((info) =>
      info.handle === "handle.invalid" ? null : info.handle,
    ),
    Effect.orElseSucceed(() => null),
  );
});

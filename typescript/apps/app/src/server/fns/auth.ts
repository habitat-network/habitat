import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { upsertConnectedOrg } from "@/db";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import {
  CurrentSession,
  currentMember,
  refreshMemberships,
} from "@/server/effect/member";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import { AppEnv, Database, OAuth, messageOf } from "@/server/effect/services";
import { confirm, ensureInbox } from "@/server/groupWrites";
import { readGroupProfile, requireGroupAdmin } from "@/server/groups";
import { EMAIL_DOMAIN_NOT_FOUND_MESSAGE } from "internal";
import { FLOWS, type OAuthFlow, redirectUri } from "@/server/oauth";
import { GroupHosts } from "@/server/hosts/groupHosts";

// Sign-in, sign-out, and connecting a group. The app is a plain atproto
// OAuth client of the Habitat instance: members sign in with their handle
// (or work email), and an admin connects a group by running the same flow
// with the group's DID, which pear routes through its admin approval. Both
// sessions are stored in D1 under their DID.

// authorize begins flow for loginHint, returning the URL the browser
// should go to next. The flow comes back to its own callback route (see
// FLOWS), which is how the app tells which one finished. state is anything
// else the callback needs; the OAuth client keeps it in D1 under the random
// `state` it sends, so it never leaves the server.
const authorize = Effect.fn("authorize")(function* (
  flow: OAuthFlow,
  loginHint: string,
  options: { state?: GroupFlowState; prompt?: "create" } = {},
) {
  const oauth = yield* OAuth;
  const env = yield* AppEnv;
  const url = yield* Effect.tryPromise({
    try: () =>
      oauth.authorize(loginHint, {
        redirect_uri: redirectUri(env.APP_BASE_URL, flow),
        scope: FLOWS[flow].scope,
        state: options.state && JSON.stringify(options.state),
        prompt: options.prompt,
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

// GroupFlowState is what a group connect or create carries to its callback:
// the member who started it, so the callback finishes it only while that
// member is still the one signed in, and for a connect, the group it is
// for. The OAuth client's state isn't tied to the browser that started the
// flow, so without memberDid a callback URL loaded in someone else's
// browser would finish there as whoever is signed in (for a create, adding
// them to the new group).
const GroupFlowState = Schema.Struct({
  memberDid: Schema.String,
  orgDid: Schema.optional(Schema.String),
});
type GroupFlowState = typeof GroupFlowState.Type;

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
    runEffect("auth.startLogin", authorize("member", data.handle.trim())),
  );

// startGroupConnect begins the OAuth flow for the group's one session,
// which only an admin may: the session serves every member (the app checks
// each one's roles before writing for them, see groupAuthz.ts), and pear
// narrows it to the roles of the member who authorizes it.
// pear asks the admin to approve it, then redirects back to
// /oauth/connect/callback.
export const startGroupConnect = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("auth.startGroupConnect", ({ did, org }) =>
      Effect.gen(function* () {
        yield* requireGroupAdmin(
          did,
          org,
          "Only an admin of this group can connect it. Ask an admin to connect it.",
        );
        const { redirectUrl } = yield* authorize("connect", org, {
          state: { memberDid: did, orgDid: org },
        });
        return { redirectUrl: withLoginHint(redirectUrl, did) };
      }),
    ),
  );

// startCreateGroup begins creating an org.atgrp group: pear's create-group
// page asks for the group's name and handle, signs the member in, creates
// the group with them as its admin, and redirects back to
// /oauth/create/callback with a session for the group.
export const startCreateGroup = createServerFn({ method: "POST" }).handler(() =>
  runEffect(
    "auth.startCreateGroup",
    Effect.gen(function* () {
      const did = yield* currentMember;
      const env = yield* AppEnv;
      const { redirectUrl } = yield* authorize("create", env.APP_HABITAT_URL, {
        state: { memberDid: did },
        prompt: "create",
      });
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

// OAuthRedirect is a route a callback sends the browser to, typed so the
// callback route can pass it straight to `redirect`. TanStack's own
// ToOptions won't do: its fields also take updater functions, which a server
// function can't return.
export type OAuthRedirect =
  { to: "/" | "/login" } | { to: "/g/$org"; params: { org: string } };

const CallbackInput = Schema.decodeUnknownSync(
  Schema.Struct({ params: Schema.Record(Schema.String, Schema.String) }),
);

// callback finishes flow's token exchange with the query its route got,
// returning the new session and the state the flow started with. The
// redirect URI must be the one the flow started with, or the PDS refuses
// the code.
const callback = Effect.fn("callback")(function* (
  flow: OAuthFlow,
  params: Record<string, string>,
) {
  const oauth = yield* OAuth;
  const env = yield* AppEnv;
  return yield* Effect.tryPromise({
    try: () =>
      oauth.callback(new URLSearchParams(params), {
        redirect_uri: redirectUri(env.APP_BASE_URL, flow),
      }),
    catch: (cause) =>
      new BadRequest({ message: `Sign-in failed: ${messageOf(cause)}` }),
  });
});

// groupFlowState reads a group flow's state back, and whether the member
// who started it is still the one signed in.
const groupFlowState = Effect.fn("groupFlowState")(function* (
  state: string | null,
) {
  const session = yield* CurrentSession;
  const decoded = yield* Effect.try({
    try: () => JSON.parse(state ?? "null") as unknown,
    catch: () => new BadRequest({ message: "Sign-in failed: bad state" }),
  }).pipe(
    Effect.flatMap(Schema.decodeUnknownEffect(GroupFlowState)),
    Effect.mapError(
      () => new BadRequest({ message: "Sign-in failed: bad state" }),
    ),
  );
  return {
    ...decoded,
    // DIDs the app wrote itself when the flow started.
    memberDid: decoded.memberDid as DidString,
    stillSignedIn: session.data.did === decoded.memberDid,
  };
});

// completeSignIn finishes a member's sign-in (/oauth/callback): it sets the
// session cookie and remembers their groups. A member's sign-in carries no
// state. One that does is a group's flow started before group flows had
// their own routes, and finishing it here would sign the browser in as the
// group.
export const completeSignIn = createServerFn({ method: "POST" })
  .validator(CallbackInput)
  .handler(({ data }): Promise<OAuthRedirect> =>
    runEffect(
      "auth.completeSignIn",
      Effect.gen(function* () {
        const session = yield* CurrentSession;
        const { session: oauthSession, state } = yield* callback(
          "member",
          data.params,
        );
        if (state !== null) {
          return yield* new BadRequest({
            message: "Sign-in failed: this sign-in is stale. Try again.",
          });
        }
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
        return { to: "/" } as const;
      }),
    ),
  );

// completeGroupConnect finishes an admin connecting a group
// (/oauth/connect/callback): it checks the session that came back really is
// the group's, and that the member who started it is still the one signed
// in, then records the group as connected.
export const completeGroupConnect = createServerFn({ method: "POST" })
  .validator(CallbackInput)
  .handler(({ data }): Promise<OAuthRedirect> =>
    runEffect(
      "auth.completeGroupConnect",
      Effect.gen(function* () {
        const { session: oauthSession, state } = yield* callback(
          "connect",
          data.params,
        );
        const flow = yield* groupFlowState(state);
        if (!flow.stillSignedIn) return { to: "/login" } as const;
        if (!flow.orgDid || oauthSession.did !== flow.orgDid) {
          return yield* new Forbidden({
            message:
              "You signed in as a different identity than the group being connected",
          });
        }
        const org = oauthSession.did;
        yield* connectOrg(org, flow.memberDid);
        yield* Effect.logInfo("group connected", { org, by: flow.memberDid });
        return { to: "/g/$org", params: { org } } as const;
      }),
    ),
  );

// completeGroupCreate finishes a member creating a group
// (/oauth/create/callback): it keeps the new group's session as its own,
// which its creator also manages it with, and confirms the creator's
// membership.
//
// A connected group's stream starts at once, best-effort (see connectOrg).
export const completeGroupCreate = createServerFn({ method: "POST" })
  .validator(CallbackInput)
  .handler(({ data }): Promise<OAuthRedirect> =>
    runEffect(
      "auth.completeGroupCreate",
      Effect.gen(function* () {
        const { session: oauthSession, state } = yield* callback(
          "create",
          data.params,
        );
        const flow = yield* groupFlowState(state);
        if (!flow.stillSignedIn) return { to: "/login" } as const;
        const org = oauthSession.did;
        yield* connectOrg(org, flow.memberDid);
        // The creator's confirmation puts the group on their own list.
        yield* confirm(flow.memberDid, org);
        yield* refreshMemberships().pipe(
          Effect.catch((e) => Effect.logWarning("listing groups failed", e)),
        );
        yield* Effect.logInfo("created group", { org, by: flow.memberDid });
        return { to: "/g/$org", params: { org } } as const;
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
  const db = yield* Database;
  const hosts = yield* GroupHosts;
  const profile = yield* readGroupProfile(org, org);
  yield* Effect.promise(() =>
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

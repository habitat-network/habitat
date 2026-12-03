import type { Agent } from "@atproto/lex";

// How the app makes calls as an OAuth session. Every session lives in one
// SessionHost Durable Object (see sessionHost.ts), which holds its OAuth
// client and makes every call made as it, so refresh tokens (pear rotates
// them) are only ever used from one place. This module is the Worker side:
// a SessionAgent is an @atproto/lex Agent whose requests are made by the
// session's SessionHost.
//
// A member's own session is keyed by their DID. A group is always called
// through the session the signed-in member approved for it when they
// connected the group (see memberNamespace): pear narrows it to that
// member's roles. Each member's session of a group has its own host.

// A SessionAgent calls as one session.
export interface SessionAgent extends Agent {
  // fetchHandler takes a path on the session's server, or an absolute URL
  // (a stream's upgrade request), like the OAuth session's own. It rejects
  // with SessionUnavailable when the session can't be used.
  fetchHandler(path: string, init?: RequestInit): Promise<Response>;
  // status says whether the session is usable: with the authorization
  // server it signed in at (pear, or the member's own PDS) if so, or why not
  // (never signed in, revoked, or refused its refresh).
  status(): Promise<SessionStatus>;
}

export type SessionStatus = { issuer?: string } | { unavailable: string };

// SessionUnavailable: the session can't be used.
export class SessionUnavailable extends Error {
  override readonly name = "SessionUnavailable";
}

// memberNamespace is where the group sessions a member approved are kept.
export function memberNamespace(member: string): string {
  return `member:${member}`;
}

// hostName names the SessionHost of a session: did's own, or the session of
// group did that member approved.
export function hostName(did: string, member?: string): string {
  return `${member ? memberNamespace(member) : ""}|${did}`;
}

// parseHostName is hostName's inverse: the session a host was named for.
export function parseHostName(name: string): {
  did: string;
  member?: string;
} {
  const bar = name.indexOf("|");
  const namespace = name.slice(0, bar);
  const prefix = memberNamespace("");
  return {
    did: name.slice(bar + 1),
    member: namespace.startsWith(prefix)
      ? namespace.slice(prefix.length)
      : undefined,
  };
}

// A request the Worker side sends its host is for this origin when its
// target is a path on the session's server, and for the target's own URL
// when that is absolute.
export const HOST_ORIGIN = "https://session.invalid";

// Set on a host's reply when the session is unavailable (the body is the
// message), as opposed to an answer from the server the call was for.
export const HOST_UNAVAILABLE = "x-session-unavailable";

// sessionAgent is the Agent for did's own session, or with member for the
// session of group did that member approved. member may be decided later
// (a promise), for a caller that has to look up which session to use.
export function sessionAgent(
  env: Pick<Env, "SESSIONS">,
  did: string,
  member?: string | Promise<string | undefined>,
): SessionAgent {
  const host = async () =>
    env.SESSIONS.get(env.SESSIONS.idFromName(hostName(did, await member)));
  return {
    did: did as Agent["did"],
    async fetchHandler(path, init) {
      const res = await (
        await host()
      ).fetch(new Request(new URL(path, HOST_ORIGIN), init));
      if (res.headers.has(HOST_UNAVAILABLE)) {
        throw new SessionUnavailable(await res.text());
      }
      return res;
    },
    status: async () => (await host()).status(),
  };
}

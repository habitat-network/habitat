import type { Agent } from "@atproto/lex";

// How the app makes calls as an OAuth session. Every session lives in one
// SessionHost Durable Object (see sessionHost.ts), which holds its OAuth
// client and makes every call made as it, so refresh tokens (pear rotates
// them) are only ever used from one place. This module is the Worker side:
// a SessionAgent is an @atproto/lex Agent whose requests are made by the
// session's SessionHost.
//
// The app's own sessions are keyed by DID. A group session a member
// authorized (see managerNamespace) is a separate session of the same DID,
// so it has its own host.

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

// managerNamespace is where the group sessions a member authorized are kept.
export function managerNamespace(member: string): string {
  return `manage:${member}`;
}

// hostName names the SessionHost of a session.
export function hostName(did: string, manager?: string): string {
  return `${manager ? managerNamespace(manager) : ""}|${did}`;
}

// parseHostName is hostName's inverse: the session a host was named for.
export function parseHostName(name: string): {
  did: string;
  manager?: string;
} {
  const bar = name.indexOf("|");
  const namespace = name.slice(0, bar);
  const prefix = managerNamespace("");
  return {
    did: name.slice(bar + 1),
    manager: namespace.startsWith(prefix)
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

// sessionAgent is the Agent for did's session (the one manager authorized,
// if given).
export function sessionAgent(
  env: Pick<Env, "SESSIONS">,
  did: string,
  manager?: string,
): SessionAgent {
  const host = () =>
    env.SESSIONS.get(env.SESSIONS.idFromName(hostName(did, manager)));
  return {
    did: did as Agent["did"],
    async fetchHandler(path, init) {
      const res = await host().fetch(
        new Request(new URL(path, HOST_ORIGIN), init),
      );
      if (res.headers.has(HOST_UNAVAILABLE)) {
        throw new SessionUnavailable(await res.text());
      }
      return res;
    },
    status: () => host().status(),
  };
}

import type { Agent } from "@atproto/lex";

// How the app makes calls as an OAuth session. Every session lives in one
// SessionHost Durable Object (see sessionHost.ts), which holds its OAuth
// client and makes every call made as it, so refresh tokens (pear rotates
// them) are only ever used from one place. This module is the Worker side:
// a SessionAgent is an @atproto/lex Agent whose requests are made by the
// session's SessionHost.
//
// Sessions are keyed by DID: a member's own, and a group's one session,
// which an admin connected and the app uses on every member's behalf.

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

// hostName names the SessionHost of did's session.
export function hostName(did: string): string {
  return `|${did}`;
}

// parseHostName is hostName's inverse: the DID a host was named for.
export function parseHostName(name: string): string {
  return name.slice(name.indexOf("|") + 1);
}

// A request the Worker side sends its host is for this origin when its
// target is a path on the session's server, and for the target's own URL
// when that is absolute.
export const HOST_ORIGIN = "https://session.invalid";

// Set on a host's reply when the session is unavailable (the body is the
// message), as opposed to an answer from the server the call was for.
export const HOST_UNAVAILABLE = "x-session-unavailable";

// sessionAgent is the Agent for did's session.
export function sessionAgent(
  env: Pick<Env, "SESSIONS">,
  did: string,
): SessionAgent {
  const host = () => env.SESSIONS.get(env.SESSIONS.idFromName(hostName(did)));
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

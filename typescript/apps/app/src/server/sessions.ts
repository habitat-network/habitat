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
  // (a stream's upgrade request), like the OAuth session's own.
  fetchHandler(path: string, init?: RequestInit): Promise<Response>;
  // ready resolves once the session is usable and rejects with
  // SessionUnavailable when there is none (never signed in, revoked, or
  // refused its refresh).
  ready(): Promise<void>;
  // issuer is the authorization server the session signed in at: pear, or
  // the member's own PDS.
  issuer(): Promise<string | undefined>;
}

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

// The header on the requests the Worker side sends its host that names what
// to call: a path on the session's server, or an absolute URL.
export const HOST_TARGET = "x-session-target";
// Set on a host's reply when the session is unavailable (the body is the
// message), as opposed to an answer from the server the call was for.
export const HOST_UNAVAILABLE = "x-session-unavailable";

const HOST_ORIGIN = "https://session.invalid";

// sessionAgent is the Agent for did's session (the one manager authorized,
// if given).
export function sessionAgent(
  env: Pick<Env, "SESSIONS">,
  did: string,
  manager?: string,
): SessionAgent {
  const host = () =>
    env.SESSIONS.get(env.SESSIONS.idFromName(hostName(did, manager)));
  const status = async () => {
    const res = await host().status();
    if ("unavailable" in res) throw new SessionUnavailable(res.unavailable);
    return res;
  };
  return {
    did: did as Agent["did"],
    async fetchHandler(path, init) {
      const request = new Request(HOST_ORIGIN, init);
      request.headers.set(HOST_TARGET, path);
      const res = await host().fetch(request);
      if (res.headers.has(HOST_UNAVAILABLE)) {
        throw new SessionUnavailable(await res.text());
      }
      return res;
    },
    ready: async () => {
      await status();
    },
    issuer: async () => (await status()).issuer,
  };
}

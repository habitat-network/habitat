import { DurableObject } from "cloudflare:workers";
import { sessionNeedsRefresh } from "internal/oauthClient";

// SessionRefresher refreshes one OAuth session's tokens. There is one per
// session (named for its namespace and DID), so every refresh of a session
// runs here, one at a time, whichever isolate asked.
//
// Pear rotates refresh tokens: the old one stops working once used. Two
// isolates refreshing the same session at once would each send the same
// token and one would lose, which the client treats as a revoked session.
// A Worker's own lock can't prevent that (it only serializes within the
// isolate, and is cancelled with its request), so the client asks this
// object to refresh before it would itself (see createOAuthClient's
// refreshSession). The refresh runs here, not tied to the asking request, and
// the rotated tokens land in D1 for the caller to read back.

export class SessionRefresher extends DurableObject<Env> {
  private inflight: Promise<void> | undefined;

  // refresh refreshes did's session (the one manager authorized, if given)
  // if its access token is about to expire. Concurrent calls share one run.
  refresh(did: string, manager: string | null): Promise<void> {
    this.inflight ??= this.run(did, manager ?? undefined).finally(() => {
      this.inflight = undefined;
    });
    return this.inflight;
  }

  private async run(did: string, manager?: string): Promise<void> {
    const { createOAuthClient, sessionStore } = await import("./oauth");
    const session = await sessionStore(this.env, manager).get(did);
    if (!session || !sessionNeedsRefresh(session)) return;
    // restore(did, true) forces the refresh and stores the new tokens. This
    // client doesn't delegate, or it would ask this object again.
    await createOAuthClient(this.env, manager, { delegate: false }).restore(
      did,
      true,
    );
  }
}

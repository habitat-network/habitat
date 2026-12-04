import { DurableObject } from "cloudflare:workers";
import { PdsSession, type HostRequest, type SessionStatus } from "./pdsSession";

// UserHost holds one member's OAuth session: one Durable Object per member,
// named by their DID, which makes every call the app makes as them (see
// PdsSession). Forgetting a member's session deletes only the session.
export class UserHost extends DurableObject<Env> {
  private readonly session: PdsSession;

  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    const did = ctx.id.name;
    if (!did) throw new Error("a UserHost is named by its member's DID");
    this.session = new PdsSession(env, did, async () => {});
  }

  send(req: HostRequest): Promise<Response> {
    return this.session.send(req);
  }

  status(): Promise<SessionStatus> {
    return this.session.status();
  }
}

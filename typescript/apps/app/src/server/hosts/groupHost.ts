import { deleteConnectedOrg, getDb } from "@/db";
import { OrgStream } from "@/server/stream/orgStream";
import { PdsSession, type HostRequest, type SessionStatus } from "./pdsSession";

// GroupHost holds one group's OAuth session, which an admin connected: one
// Durable Object per group, named by the group's DID, which makes every
// call the app makes as the group (see PdsSession) and follows the group's
// stream with that same session (OrgStream, whose objects it took over:
// same names, so saved cursors carry on).
//
// The group's session is what makes it connected, so forgetting the session
// disconnects the group too, as if it had never been connected.
export class GroupHost extends OrgStream {
  private readonly session: PdsSession;

  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    const did = ctx.id.name;
    if (!did) throw new Error("a GroupHost is named by its group's DID");
    this.session = new PdsSession(env, did, () =>
      deleteConnectedOrg(getDb(env), did),
    );
  }

  send(req: HostRequest): Promise<Response> {
    return this.session.send(req);
  }

  status(): Promise<SessionStatus> {
    return this.session.status();
  }

  // The stream reaches pear with the host's own session: no hop to another
  // object.
  protected override streamFetch(
    input: string,
    init?: RequestInit,
  ): Promise<Response> {
    return this.session.fetch(input, init);
  }
}

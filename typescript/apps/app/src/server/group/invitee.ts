import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { OAuth } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";
import type { HabitatError } from "@/server/xrpc/errors";

// Who an invite is for. Kept out of ../fns/manage.ts because a server-fn
// module's other exports stay in the client bundle.

// isEmail tells an email from a handle, which may be typed with a leading @.
export const isEmail = (value: string) =>
  value.indexOf("@") > 0 && !value.startsWith("did:");

// resolveInvitee is the account an invite typed as a handle, DID or email is
// for. An email gets an identity here if it has none, since being invited is
// what entitles it to one; the group's host checks that the member's roles
// let them invite.
export const resolveInvitee = Effect.fn("resolveInvitee")(function* (
  org: DidString,
  typed: string,
) {
  const who = typed.trim().replace(/^@/, "");
  if (isEmail(who)) {
    const xrpc = yield* Xrpc;
    const { did } = yield* xrpc
      .asGroup(org)
      .call(network.habitat.emaildomain.provisionMember.main, {
        body: { email: who.toLowerCase() },
      })
      .pipe(
        Effect.mapError((e) => {
          const message = e._tag === "HabitatError" && emailProblem(e);
          return message ? new BadRequest({ message }) : e;
        }),
      );
    return did;
  }
  const oauth = yield* OAuth;
  const { did } = yield* Effect.tryPromise({
    try: () => oauth.identityResolver.resolve(who),
    catch: () => new BadRequest({ message: `Couldn't find ${who}` }),
  });
  return did;
});

// emailProblem says why a group's host wouldn't give an email an identity, if
// it's something the inviter can act on. Only Habitat has the method, so a
// host without it isn't Habitat.
function emailProblem(e: HabitatError): string | undefined {
  if (e.error === "NotAuthorized") {
    return "Your roles don't let you invite people to this group.";
  }
  if (e.error === "InvalidEmail") return "Enter a valid email address.";
  if (e.error === "MethodNotImplemented" || e.status === 404) {
    return "This group isn't hosted on Habitat, so it can't invite by email. Use their handle.";
  }
  return undefined;
}

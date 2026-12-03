import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { EMAIL_DOMAIN_NOT_FOUND_MESSAGE } from "internal";
import { BadRequest } from "@/server/effect/errors";
import { OAuth, messageOf } from "@/server/effect/services";
import type { OAuthAppState } from "@/server/habitatClient";
import { scopeFor } from "@/server/oauth";

// Starting the app's OAuth flows. These live outside fns/ so that server
// functions in other files can start a flow (joining a group goes straight
// on to connecting it) without importing another server-function module,
// which the client build would then bundle.

// authorize begins an OAuth flow for loginHint, returning the URL the
// browser should go to next.
export const authorize = Effect.fn("authorize")(function* (
  loginHint: string,
  state: OAuthAppState,
  prompt?: "create",
) {
  const oauth = yield* OAuth;
  const url = yield* Effect.tryPromise({
    try: () =>
      oauth.authorize(loginHint, {
        scope: scopeFor(state.kind),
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

// connectFlow begins connecting member to org (see startGroupConnect),
// returning the URL the browser should go to next.
export const connectFlow = (member: DidString, org: string) =>
  authorize(org, { kind: "org", orgDid: org, memberDid: member });

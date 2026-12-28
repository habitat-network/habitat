import type {
  Main,
  Procedure,
  Query,
  Service,
  XrpcOptions,
  XrpcResponseBody,
} from "@atproto/lex";
import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { type Duration, Effect } from "effect";
import { SIGN_IN_AGAIN, UNREACHABLE } from "@/lib/connectors";
import {
  ConnectorsError,
  type ConnectorsFailure,
  HabitatError,
  NotFound,
} from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";

// The client of the service that runs the group's connectors
// (APP_CONNECTORS_URL). It is called as the signed-in member, whose PDS signs
// each call for it, and decides itself what they may do.

// connectorsUrl is where the service is, or undefined when this deployment has
// none: then there is no connectors page, and nothing is called.
export function connectorsUrl(
  env: Pick<Env, "APP_CONNECTORS_URL">,
): URL | undefined {
  const url: string = env.APP_CONNECTORS_URL;
  return url ? new URL(url) : undefined;
}

// did:web writes the colon before a port as %3A.
const serviceOf = (url: URL) =>
  `did:web:${encodeURIComponent(url.host)}#habitat_connectors` as Service;

// The service's methods that any member may call. It refuses these only to
// someone it doesn't see as a member, and the others to who is no admin.
const MEMBER_METHODS = new Set<string>([
  network.habitat.connector.list.$lxm,
  network.habitat.connector.refreshConnections.$lxm,
  network.habitat.connector.notion.getStatus.$lxm,
  network.habitat.connector.salesforce.getOwnStatus.$lxm,
]);

// lacksPermission: the member's PDS would not sign the call, as their session
// is from before the app asked for the permission. The reference PDS has a name
// for it. Pear calls it Forbidden, as the service calls its own refusal, which
// the PDS passes on: only the message tells them apart.
const lacksPermission = ({ status, error, detail }: HabitatError) =>
  status === 403 &&
  (error === "ScopeMissingError" ||
    (error === "Forbidden" &&
      detail?.includes("the token's scopes do not cover")));

// failureOf is what a failed call means to the reader. Whatever isn't an answer
// of the service's own is that it can't be reached: no answer in time, one that
// doesn't fit, or a PDS that can't find it.
function failureOf(e: HabitatError): ConnectorsFailure {
  if (lacksPermission(e)) return "signIn";
  switch (e.error) {
    case "Forbidden":
      return MEMBER_METHODS.has(e.nsid) ? "notMember" : "notAdmin";
    case "NotSetUp":
      return "notSetUp";
    case "UnknownConnector":
      return "unknownConnector";
    case "UnknownOrg":
      return "unknownOrg";
    case "ReturnToNotAllowed":
      return "returnTo";
    case "InvalidSince":
      return "invalidSince";
    default:
      return "unreachable";
  }
}

const SENTENCES: Record<ConnectorsFailure, string> = {
  unreachable: UNREACHABLE,
  signIn: SIGN_IN_AGAIN,
  notMember: "Only members of this group can see its connectors.",
  notAdmin: "Your roles don't let you configure this group's connectors.",
  notSetUp: "This connector isn't running. Set it up first.",
  unknownConnector: "Habitat has no such connector here.",
  unknownOrg:
    "Connectors can't be set up for this group, as another Habitat hosts it.",
  returnTo: "Connectors can't be set up from this address of the app.",
  invalidSince: "Choose a date from 2015 on that isn't in the future.",
};

export const connectorsError = (reason: ConnectorsFailure, message?: string) =>
  new ConnectorsError({ reason, message: message ?? SENTENCES[reason] });

// callConnectors calls one of the service's methods as did.
export const callConnectors = <const M extends Query | Procedure>(
  did: DidString,
  method: Main<M>,
  options: XrpcOptions<M>,
  timeout: Duration.Input = "10 seconds",
) =>
  Effect.gen(function* () {
    const url = connectorsUrl(yield* AppEnv);
    if (!url) {
      return yield* new NotFound({
        message: "Habitat has no connectors here.",
      });
    }
    const answer: XrpcResponseBody<M> = yield* (yield* Xrpc)
      .asUser(did)
      .via(serviceOf(url))
      .call(method, options)
      .pipe(
        Effect.timeoutOrElse({
          duration: timeout,
          orElse: () =>
            Effect.logWarning("the connectors service did not answer").pipe(
              Effect.andThen(Effect.fail(connectorsError("unreachable"))),
            ),
        }),
        // The page gets a sentence, so what went wrong is only in the log.
        Effect.catchTag("HabitatError", (e) =>
          Effect.logWarning("a call to the connectors service failed", e).pipe(
            Effect.andThen(Effect.fail(connectorsError(failureOf(e)))),
          ),
        ),
      );
    return answer;
  });

// onFailure recovers from a call that failed for reason, and leaves every other
// failure as it is.
export const onFailure =
  <A2, E2, R2>(
    reason: ConnectorsFailure,
    f: (e: ConnectorsError) => Effect.Effect<A2, E2, R2>,
  ) =>
  <A, E, R>(
    self: Effect.Effect<A, E, R>,
  ): Effect.Effect<A | A2, E | E2, R | R2> =>
    Effect.catch(self, (e): Effect.Effect<A2, E | E2, R2> =>
      e instanceof ConnectorsError && e.reason === reason
        ? f(e)
        : Effect.fail(e),
    );

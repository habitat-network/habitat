import {
  LexValidationError,
  XrpcAuthenticationError,
  XrpcInternalError,
  XrpcResponseError,
  type XrpcFailure,
} from "@atproto/lex";
import type { DidString } from "@atproto/syntax";
import { Effect, Predicate, Schema } from "effect";

// The errors a call to a PDS or a group's host can fail with, and how a
// failed XRPC call becomes one of them.

// SessionExpired: pear no longer accepts the OAuth session the app holds for
// `did` (a call came back 401 after the OAuth client's own refresh-and-retry,
// or the session couldn't be restored at all). When `did` is the signed-in
// member, the runner signs them out; when it's an org, the org needs
// reconnecting, which the member's own login has nothing to do with.
export class SessionExpired extends Schema.TaggedError<SessionExpired>()(
  "SessionExpired",
  { did: Schema.String, message: Schema.String },
) {}

// HabitatError: a call to the Habitat instance failed for any other reason.
// `status` is the HTTP status (0 when the request never completed) and
// `error` the XRPC error name, when pear sent one.
export class HabitatError extends Schema.TaggedError<HabitatError>()(
  "HabitatError",
  {
    nsid: Schema.String,
    status: Schema.Number,
    error: Schema.optional(Schema.String),
    message: Schema.String,
    // pear's own explanation for a rejected request (the `message` of its
    // error body), which is written for the person who made the request.
    detail: Schema.optional(Schema.String),
  },
) {}

export type CallError = HabitatError | SessionExpired;

// What a HabitatError means, decided here so call sites don't each read
// statuses and error names their own way. Use with catchWhen:
//
//   read.pipe(catchWhen(isNotFound, () => Effect.succeed(undefined)))
//
// Pear answers a call it refuses in one of two ways. A group's session
// refused in its own group's space (the connecting admin lost the role) is
// 403 NotAuthorized, which says nothing about the member asking. Anyone else
// is answered 400 SpaceNotFound, the same as for a space that isn't there, so
// "absent" can't be told from "refused". Never use these to decide membership
// or to delete index rows; isCredentialRefused is the one that may.

// isRefusal: the host turned the request down (any 4xx: no access, no such
// space or record, a bad request). An expired session or the host itself
// failing is not a refusal.
export const isRefusal = (e: HabitatError) => e.status >= 400 && e.status < 500;

// isNotFound: the record, blob or repo asked for isn't there. Pear answers
// these as 400 with the error's name (404 means no such method), so the name
// is what counts; a 404 or 410 is kept for other hosts, such as PDSes.
export const isNotFound = (e: HabitatError) =>
  e.status === 404 ||
  e.status === 410 ||
  e.error === "RecordNotFound" ||
  e.error === "BlobNotFound" ||
  e.error === "RepoNotFound";

// isCredentialRefused: a group refused the member the space credential they
// asked for, because of who they are. The authority also refuses for the
// app's sake (AppNotAuthorized) or its own (RepoTakendown), so the name
// counts, not the status. NotAuthorized is the lexicon's generic refusal and
// may stand for AccountNotAuthorized, but only from this method: from any
// other it is about the group's own session, not the member.
export const isCredentialRefused = (e: HabitatError) =>
  e.nsid === "com.atproto.space.authorizeSpaceSync" &&
  (e.error === "AccountNotAuthorized" || e.error === "NotAuthorized");

// isUnavailable: the host never answered, or failed (5xx).
export const isUnavailable = (e: HabitatError) =>
  e.status === 0 || e.status >= 500;

// errorNamed: the host answered with the XRPC error called name.
export const errorNamed = (name: string) => (e: HabitatError) =>
  e.error === name;

// catchWhen recovers from the HabitatErrors that when holds for, and leaves
// every other failure (an expired session included) as it is.
export const catchWhen =
  <A2, E2 = never, R2 = never>(
    when: (e: HabitatError) => boolean,
    f: (e: HabitatError) => Effect.Effect<A2, E2, R2>,
  ) =>
  <A, E, R>(
    self: Effect.Effect<A, E, R>,
  ): Effect.Effect<A | A2, E | E2, R | R2> =>
    Effect.catch(self, (e): Effect.Effect<A2, E | E2, R2> =>
      e instanceof HabitatError && when(e) ? f(e) : Effect.fail(e),
    );

// unless reads the host answering with the XRPC error called name as
// success: the outcome the caller asked for (RecordNotFound for a delete).
export const unless = (name: string) =>
  catchWhen(errorNamed(name), () => Effect.void);

// messageOf is an error's message followed by those of its causes, since
// the OAuth client wraps what actually went wrong (a resolver failing, a
// refused request) in a generic message of its own.
export function messageOf(cause: unknown): string {
  const messages: string[] = [];
  for (let e = cause, depth = 0; e != null && depth < 5; depth++) {
    const message =
      Predicate.hasProperty(e, "message") && Predicate.isString(e.message)
        ? e.message
        : String(e);
    if (messages.at(-1) !== message) messages.push(message);
    e = Predicate.hasProperty(e, "cause") ? e.cause : undefined;
  }
  return messages.join(": ");
}

// classify is the typed error for a failed call made as `did`.
//
// proxied is true for a call made to a group through the member's pear
// (atproto-proxy). Pear answers a denied action there with a 401 whose body
// the proxy strips, so it can't be told from a lapsed session; the member's
// own session was restored fine to get that far, so it is reported as a
// refusal (403) rather than signing the member out. A 401 that names the
// session itself (SessionUnavailable) is always an expired session.
export function classify(
  did: DidString,
  proxied: boolean,
  failure: XrpcFailure,
): CallError {
  const nsid = failure.method.nsid;
  const message = messageOf(failure);
  if (failure instanceof XrpcResponseError) {
    if (failure.error === "SessionUnavailable") {
      return new SessionExpired({ did, message });
    }
    if (failure instanceof XrpcAuthenticationError) {
      return proxied
        ? new HabitatError({
            nsid,
            status: 403,
            error: failure.error,
            message,
            detail: detailOf(failure),
          })
        : new SessionExpired({ did, message });
    }
    return new HabitatError({
      nsid,
      status: failure.status,
      error: failure.error,
      message,
      detail: detailOf(failure),
    });
  }
  // The typed client wraps a request that doesn't match the method's schema
  // in an XrpcInternalError; it is the 400 pear would have answered.
  if (
    failure instanceof XrpcInternalError &&
    failure.cause instanceof LexValidationError
  ) {
    return new HabitatError({
      nsid,
      status: 400,
      error: "InvalidRequest",
      message,
    });
  }
  return new HabitatError({ nsid, status: 0, message });
}

function detailOf(failure: { readonly body: unknown }): string | undefined {
  const body = failure.body;
  return Predicate.hasProperty(body, "message") &&
    Predicate.isString(body.message) &&
    body.message
    ? body.message
    : undefined;
}

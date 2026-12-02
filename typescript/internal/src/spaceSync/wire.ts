import {
  type Agent,
  type XrpcFailure,
  XrpcInvalidResponseError,
  XrpcResponseError,
} from "@atproto/lex";
import { SpaceRef, isSpaceRefString } from "@atproto/syntax";
import { Effect } from "effect";
import { InvalidSpaceRefError } from "./errors";

/**
 * fetch that refuses redirects. Uses `redirect: "manual"` and a status check
 * rather than `redirect: "error"`, which Cloudflare Workers reject outright
 * ("error" isn't implemented at the edge).
 */
export const fetchNoRedirect = async (
  url: URL,
  init: RequestInit = {},
): Promise<Response> => {
  const res = await fetch(url, { ...init, redirect: "manual" });
  if (res.type === "opaqueredirect" || (res.status >= 300 && res.status < 400))
    throw new Error(`refused redirect from ${url}`);
  return res;
};

/**
 * An xrpc Agent for `service` that adds the space signature headers from
 * `sign` to every request. Redirects are refused: the signature is addressed
 * to one host and must not be replayed to another.
 */
export const signedAgent = (
  service: string,
  sign: () => Promise<Record<string, string>>,
): Agent => ({
  fetchHandler: async (path, init) => {
    const headers = new Headers(init.headers);
    for (const [name, value] of Object.entries(await sign()))
      headers.set(name, value);
    return fetchNoRedirect(new URL(path, service), { ...init, headers });
  },
});

/** HTTP status of a failed xrpc call; 0 when no response arrived. */
export const failureStatus = (failure: XrpcFailure): number =>
  failure instanceof XrpcResponseError ||
  failure instanceof XrpcInvalidResponseError
    ? failure.response.status
    : 0;

/**
 * A space URI in the current `at:space/{did}/{type}/{skey}` form, rewriting
 * one in the spaces alpha's older `at://{did}/space/...` form. Stored data and
 * older hosts still carry the older form; support for it goes with the
 * migration to the new one.
 */
export const normalizeSpaceUri = (uri: string): string => {
  const legacy = LEGACY_SPACE_URI.exec(uri);
  return legacy ? `at:space/${legacy[1]}/${uri.slice(legacy[0].length)}` : uri;
};

// @atproto/syntax dropped its own legacy-form reader at the stable release.
const LEGACY_SPACE_URI = /^at:\/\/([^/?#\s]+)\/space\//;

/**
 * Parse an untrusted string into a SpaceRef, once, at the edge. Either space
 * URI form is accepted (see `normalizeSpaceUri`). `isSpaceRefString` accepts
 * anything round-trippable; the round trip through `SpaceRef` is the exact
 * re-check. Everything past the edge passes the SpaceRef around.
 */
export const parseSpaceRef = (
  space: string,
): Effect.Effect<SpaceRef, InvalidSpaceRefError> =>
  Effect.suspend(() => {
    const current = normalizeSpaceUri(space);
    if (!isSpaceRefString(current))
      return Effect.fail(new InvalidSpaceRefError({ space }));
    const ref = SpaceRef.parse(current);
    return ref.toString() === current
      ? Effect.succeed(ref)
      : Effect.fail(new InvalidSpaceRefError({ space }));
  });

/** listRepoOps / getRepo error codes meaning the repo itself is unavailable. */
export const REPO_UNAVAILABLE_CODES: ReadonlySet<string> = new Set([
  "RepoNotFound",
  "RepoTakendown",
  "RepoSuspended",
  "RepoDeactivated",
]);

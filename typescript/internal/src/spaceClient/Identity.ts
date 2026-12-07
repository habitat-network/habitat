import { getVerificationMaterial } from "@atproto/common-web";
import type { DidString } from "@atproto/syntax";
import {
  DOC_PATH,
  type DidDocument,
  DidPlcResolver,
  DidWebResolver,
  IdResolver,
  PoorlyFormattedDidError,
  UnsupportedDidWebPathError,
  getDidKeyFromMultibase,
  getKey,
  getPds,
} from "@atproto/identity";
import type {
  IdentityInfo,
  IdentityResolver,
} from "@atproto-labs/identity-resolver";
import { Cache, Context, Duration, Effect, Exit, Layer } from "effect";
import { SpaceClientConfig } from "./config";
import { IdentityError, errorMessage } from "./errors";
import { fetchNoRedirect } from "./wire";

export interface ResolvedIdentity {
  readonly did: DidString;
  /**
   * Repo host for this DID's space repos (`#atproto_pds`). A space authority
   * resolves like any other account, so this is also its space host.
   */
  readonly pds?: string;
  /**
   * `#atproto` signing key as a did:key. Verifies commits, service auth and,
   * for a space authority, the credentials it issues.
   */
  readonly signingKey?: string;
  /**
   * `#atproto_kem` key as a did:key: the key a reader encapsulates each
   * request's MAC secret against (see `SpaceClient`).
   */
  readonly kemKey?: string;
}

/** The `#atproto_kem` key as a did:key, or undefined if absent or malformed. */
const kemKeyOf = (doc: DidDocument): string | undefined => {
  const material = getVerificationMaterial(doc, "atproto_kem");
  if (!material) return undefined;
  try {
    return getDidKeyFromMultibase(material) ?? undefined;
  } catch {
    return undefined;
  }
};

/**
 * Every entry is optional on its own, so a caller that needs the PDS or the
 * `#atproto` key checks for it at the point of use (see `requirePds` and
 * `requireVerificationKey`).
 */
export const identityFromDoc = (
  did: DidString,
  doc: DidDocument,
): ResolvedIdentity => ({
  did,
  pds: getPds(doc),
  signingKey: getKey(doc),
  kemKey: kemKeyOf(doc),
});

/**
 * The DID's repo host, for fetching its space repos, and its space host when
 * it is a space authority.
 */
export const requirePds = (
  identity: ResolvedIdentity,
): Effect.Effect<string, IdentityError> =>
  identity.pds
    ? Effect.succeed(identity.pds)
    : Effect.fail(
        new IdentityError({
          did: identity.did,
          message: "missing #atproto_pds service",
        }),
      );

/** The key a DID signs with (`#atproto`). Checks commits and service auth. */
export const requireVerificationKey = (
  identity: ResolvedIdentity,
): Effect.Effect<string, IdentityError> =>
  identity.signingKey
    ? Effect.succeed(identity.signingKey)
    : Effect.fail(
        new IdentityError({
          did: identity.did,
          message: "missing #atproto signing key",
        }),
      );

/** Matches the library's own default. */
const DID_TIMEOUT_MS = 3000;

const DID_DOC_ACCEPT = "application/did+ld+json,application/json";

// The library's did:web and did:plc resolvers fetch with `redirect: "error"`,
// which Cloudflare Workers reject outright, so every lookup would fail there.
// These two behave the same but refuse redirects through fetchNoRedirect.

/** did:web: no did:web paths, and plain http for localhost, as upstream. */
export class NoRedirectDidWebResolver extends DidWebResolver {
  override async resolveNoCheck(did: string): Promise<unknown> {
    const parts = did.split(":").slice(2).map(decodeURIComponent);
    if (parts.length < 1 || !parts[0]) throw new PoorlyFormattedDidError(did);
    if (parts.length > 1) throw new UnsupportedDidWebPathError(did);
    const url = new URL(`https://${parts[0]}${DOC_PATH}`);
    if (url.hostname === "localhost") url.protocol = "http";
    const res = await fetchNoRedirect(url, {
      signal: AbortSignal.timeout(this.timeout),
      headers: { accept: DID_DOC_ACCEPT },
    });
    // Positively not found, versus e.g. a network error (which throws).
    if (!res.ok) return null;
    return res.json();
  }
}

/** did:plc: a 404 is not found, any other failure throws, as upstream. */
export class NoRedirectDidPlcResolver extends DidPlcResolver {
  override async resolveNoCheck(did: string): Promise<unknown> {
    const res = await fetchNoRedirect(
      new URL(`/${encodeURIComponent(did)}`, this.plcUrl),
      {
        signal: AbortSignal.timeout(this.timeout),
        headers: { accept: DID_DOC_ACCEPT },
      },
    );
    if (res.status === 404) return null;
    if (!res.ok)
      throw Object.assign(new Error(res.statusText), { status: res.status });
    return res.json();
  }
}

/**
 * Resolves DIDs through the public did:plc / did:web network, the default when
 * no `identityResolver` is configured. Only DIDs are resolved: the handle is
 * taken from the document without bidirectional verification.
 */
export const publicIdentityResolver = (
  plcUrl = "https://plc.directory",
): IdentityResolver => {
  const resolver = new IdResolver({ plcUrl, timeout: DID_TIMEOUT_MS });
  resolver.did.methods.set("web", new NoRedirectDidWebResolver(DID_TIMEOUT_MS));
  resolver.did.methods.set(
    "plc",
    new NoRedirectDidPlcResolver(plcUrl, DID_TIMEOUT_MS),
  );
  return {
    resolve: async (identifier) => {
      const didDoc = await resolver.did.ensureResolve(identifier);
      const aka = didDoc.alsoKnownAs?.find((a) => a.startsWith("at://"));
      return {
        did: didDoc.id,
        didDoc,
        handle: aka ? aka.slice("at://".length) : "handle.invalid",
      } as IdentityInfo;
    },
  };
};

export class Identity extends Context.Service<
  Identity,
  {
    readonly resolve: (
      did: DidString,
    ) => Effect.Effect<ResolvedIdentity, IdentityError>;
    /** Drop the cached document and resolve again, e.g. after a signature fails (key rotation). */
    readonly refresh: (
      did: DidString,
    ) => Effect.Effect<ResolvedIdentity, IdentityError>;
  }
>()("internal/spaceClient/Identity") {
  static readonly layer = Layer.effect(
    Identity,
    Effect.gen(function* () {
      const config = yield* SpaceClientConfig;
      const identityResolver =
        config.identityResolver ?? publicIdentityResolver();
      const cache = yield* Cache.makeWith(
        (did: DidString) =>
          Effect.tryPromise({
            try: async () =>
              (await identityResolver.resolve(did)).didDoc as DidDocument,
            catch: (error) =>
              new IdentityError({
                did,
                message: `could not resolve: ${errorMessage(error)}`,
              }),
          }).pipe(Effect.map((doc) => identityFromDoc(did, doc))),
        {
          capacity: 10_000,
          // Never cache failures: a transient PLC outage must not stick for 10 minutes.
          timeToLive: (exit) =>
            Exit.isSuccess(exit) ? Duration.minutes(10) : Duration.zero,
        },
      );
      return Identity.of({
        resolve: (did) => Cache.get(cache, did),
        refresh: (did) =>
          Cache.invalidate(cache, did).pipe(
            Effect.andThen(Cache.get(cache, did)),
          ),
      });
    }),
  );
}

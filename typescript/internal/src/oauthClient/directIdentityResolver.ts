import type { OAuthClient } from "@atproto/oauth-client";

type IdentityResolver = NonNullable<
  ConstructorParameters<typeof OAuthClient>[0]["identityResolver"]
>;
type IdentityInfo = Awaited<ReturnType<IdentityResolver["resolve"]>>;

// DirectIdentityResolver resolves identities the way a plain atproto client
// does, with no Habitat instance involved: a handle goes to an XRPC service
// (the member's PDS, or an AppView) for its DID, and a DID document comes from
// the PLC directory (did:plc) or the DID's own host (did:web). The handle a
// DID document claims has to point back at the DID, as the protocol requires.
//
// It is the OAuth client's own resolvers, minus the `redirect: "error"` fetches
// those make, which a Cloudflare Worker refuses ("use manual and check the
// response status code"). The e2e test bed runs the app this way, so that
// sign-in goes straight to the members' PDS.
export class DirectIdentityResolver implements IdentityResolver {
  readonly #handleResolver: URL;
  readonly #plcDirectory: URL;

  constructor(options: { handleResolver: string; plcDirectoryUrl?: string }) {
    this.#handleResolver = new URL(options.handleResolver);
    this.#plcDirectory = new URL(
      options.plcDirectoryUrl || "https://plc.directory/",
    );
  }

  async resolve(
    identifier: string,
    options?: { signal?: AbortSignal; noCache?: boolean },
  ): Promise<IdentityInfo> {
    const handle = identifier.startsWith("did:") ? undefined : identifier;
    const did = handle
      ? await this.resolveHandle(handle, options?.signal)
      : identifier;
    const didDoc = await this.resolveDid(did, options?.signal);
    const claimed = (didDoc.alsoKnownAs ?? [])
      .find((a) => a.startsWith("at://"))
      ?.slice("at://".length);
    // A handle the caller named has to be the one the document claims; a
    // DID's own handle is only reported when its document claims one.
    if (handle && claimed?.toLowerCase() !== handle.toLowerCase()) {
      throw new Error(`${handle} doesn't resolve back from ${did}`);
    }
    return {
      did,
      didDoc,
      handle: (claimed ?? "handle.invalid") as IdentityInfo["handle"],
    } as IdentityInfo;
  }

  private async resolveHandle(
    handle: string,
    signal?: AbortSignal,
  ): Promise<string> {
    const url = new URL(
      "/xrpc/com.atproto.identity.resolveHandle",
      this.#handleResolver,
    );
    url.searchParams.set("handle", handle);
    const body = await getJson(url, signal);
    if (typeof body?.did !== "string") {
      throw new Error(`couldn't resolve the handle ${handle}`);
    }
    return body.did;
  }

  private async resolveDid(
    did: string,
    signal?: AbortSignal,
  ): Promise<IdentityInfo["didDoc"]> {
    const doc = await getJson(this.didDocumentUrl(did), signal);
    if (doc?.id !== did) {
      throw new Error(`the DID document at ${did} has a different id`);
    }
    return doc as IdentityInfo["didDoc"];
  }

  private didDocumentUrl(did: string): URL {
    if (did.startsWith("did:plc:")) {
      return new URL(`/${encodeURIComponent(did)}`, this.#plcDirectory);
    }
    if (did.startsWith("did:web:")) {
      const [host, ...path] = did
        .slice("did:web:".length)
        .split(":")
        .map(decodeURIComponent);
      return new URL(
        path.length > 0
          ? `https://${host}/${path.join("/")}/did.json`
          : `https://${host}/.well-known/did.json`,
      );
    }
    throw new Error(`unsupported DID method: ${did}`);
  }
}

async function getJson(
  url: URL,
  signal?: AbortSignal,
): Promise<Record<string, any> | undefined> {
  const res = await fetch(url, {
    headers: { accept: "application/json" },
    signal,
  });
  if (!res.ok) throw new Error(`${url.origin}${url.pathname}: ${res.status}`);
  return (await res.json()) as Record<string, any>;
}

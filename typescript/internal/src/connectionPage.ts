// Links to pear's pages for connecting an account and for entering an org's own
// OAuth client, and reads the answer pear puts on the URL it sends the member
// back to (internal/connections/connection_page.go, client_page.go and
// return_to.go).

export interface ConnectionLink {
  provider: string;
  org: string; // org DID
  owner: "org" | "member";
  // The ID of an existing connection to authorize again.
  reconnect?: string;
  // Tick the box that lets the org's connectors read with the member's own
  // account. Pear shows it only for a new connection of the member's, to a
  // provider that allows it, and the member decides.
  share?: boolean;
  // Where to sign in instead of the provider's usual host, such as a
  // Salesforce sandbox. Pear refuses a host the provider doesn't allow.
  loginHost?: string;
  // Where pear sends the member afterwards. Pear ignores it unless the org
  // already uses this app and it shares an origin with one of the app's
  // redirect URIs. It must also be https (or http on loopback) and have no
  // userinfo.
  returnTo: string;
}

export interface ConnectionLinkSession {
  serverUrl: string; // pear's origin
  clientId: string; // this app's OAuth client ID
  did: string; // the signed-in member
}

export function connectionPageUrl(
  link: ConnectionLink,
  session: ConnectionLinkSession,
): string {
  return pageUrl(
    "/ui/connections/connect",
    session,
    {
      provider: link.provider,
      org: link.org,
      owner: link.owner,
      reconnect: link.reconnect,
      share: link.share ? "1" : undefined,
      login_host: link.loginHost,
    },
    link.returnTo,
  );
}

export function clientPageUrl(
  link: Pick<ConnectionLink, "provider" | "org" | "returnTo">,
  session: ConnectionLinkSession,
): string {
  return pageUrl(
    "/ui/connections/client",
    session,
    { provider: link.provider, org: link.org },
    link.returnTo,
  );
}

function pageUrl(
  path: string,
  session: ConnectionLinkSession,
  target: Record<string, string | undefined>,
  returnTo: string,
): string {
  const url = new URL(path, session.serverUrl);
  const params = {
    ...target,
    client_id: session.clientId,
    return_to: returnTo,
    login_hint: session.did,
  };
  for (const [name, value] of Object.entries(params)) {
    if (value) {
      url.searchParams.set(name, value);
    }
  }
  return url.toString();
}

const CONNECTION_ERRORS = ["cancelled", "denied", "expired", "failed"] as const;

export type ConnectionResult =
  | { connection: string; provider: string }
  // The org's client for the provider's app was saved.
  | { provider: string }
  | { error: (typeof CONNECTION_ERRORS)[number] };

// What pear added to the URL the member came back on, if anything. Anyone can
// write that URL, so the result is only a hint: ask pear which connections
// exist rather than trusting it, and don't render or follow its values.
export function readConnectionResult(
  search: string,
): ConnectionResult | undefined {
  const params = new URLSearchParams(search);
  const error = params.get("error");
  if (error !== null) {
    return {
      error: CONNECTION_ERRORS.find((known) => known === error) ?? "failed",
    };
  }
  const connection = params.get("connection");
  const provider = params.get("provider");
  if (!provider) {
    return undefined;
  }
  return connection ? { connection, provider } : { provider };
}

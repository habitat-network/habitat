// hasXrpcError reports whether err, or anything in its cause chain, carries the
// XRPC error name. OAuth clients wrap the habitat identity resolver's failures
// (HabitatIdentityResolverError), so its error is usually a cause.
export function hasXrpcError(err: unknown, name: string): boolean {
  for (let e = err; e instanceof Error; e = e.cause) {
    if ((e as { xrpcError?: unknown }).xrpcError === name) return true;
  }
  return false;
}

// authorizeUrlFor is where to send the browser to sign in as who, a handle, DID
// or email. authorize is the OAuth client's, for an identifier or server URL.
//
// An email at an organization's domain has no identity until its owner first
// signs in, so there is none to authorize: the sign-in starts from pear itself,
// and the email on the URL tells pear who it's for. Any other email goes on the
// URL too, so pear can have Google suggest that account. pear only passes on an
// email the sign-in names, never one it looked up from a handle.
export async function authorizeUrlFor(
  authorize: (input: string) => Promise<URL>,
  habitatUrl: string,
  who: string,
): Promise<URL> {
  // A leading @ is a handle's.
  if (who.indexOf("@") < 1) return authorize(who);
  let url: URL;
  try {
    url = await authorize(who);
  } catch (err) {
    if (!hasXrpcError(err, "EmailNotProvisioned")) throw err;
    url = await authorize(habitatUrl);
  }
  url.searchParams.set("login_hint", who);
  return url;
}

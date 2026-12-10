// Client for pear's browser session (internal/oauthserver user sessions).
// pear-pages is served by pear under /ui/, so the session cookie is
// same-origin and these calls need no credentials plumbing.

export type PearSession = { did: string; handle?: string };

const SIGN_IN_PATH = "/ui/login/session";

// Resolves the signed-in user, or null on 401. Throws on any other failure.
export async function fetchSession(): Promise<PearSession | null> {
  const res = await fetch("/ui-api/session", {
    headers: { accept: "application/json" },
  });
  if (res.status === 401) {
    return null;
  }
  if (!res.ok) {
    throw new Error(`session check failed: ${res.status}`);
  }
  return (await res.json()) as PearSession;
}

// A clean path (no empty, "." or ".." segments; one trailing slash allowed).
function isCleanPath(p: string): boolean {
  const segments = p.split("/").slice(1);
  if (segments[segments.length - 1] === "") {
    segments.pop();
  }
  return segments.every((s) => s !== "" && s !== "." && s !== "..");
}

// Mirrors validReturnTo in internal/oauthserver/user_session_endpoints.go:
// a clean path under /ui/ with an optional query, no fragment or backslash,
// where percent-encoded dot segments (%2e) count too.
export function isSafeReturnTo(p: string): boolean {
  // eslint-disable-next-line no-control-regex
  if (!p.startsWith("/ui/") || /[\\#\u0000-\u001f\u007f]/.test(p)) {
    return false;
  }
  const [rawPath] = p.split("?", 1);
  if (!isCleanPath(rawPath)) {
    return false;
  }
  let decoded: string;
  try {
    decoded = decodeURIComponent(rawPath);
  } catch {
    return false;
  }
  return decoded.startsWith("/ui/") && isCleanPath(decoded);
}

// The pear-pages URL (including the /ui base path) that signs the user in
// and comes back to returnTo, which must satisfy isSafeReturnTo.
export function signInUrl(returnTo: string): string {
  if (!isSafeReturnTo(returnTo)) {
    throw new Error(`unsafe return_to: ${returnTo}`);
  }
  return `${SIGN_IN_PATH}?return_to=${encodeURIComponent(returnTo)}`;
}

// For route loaders: returns the session, or navigates the window to
// signInUrl(current path + search) and never resolves. The hash is left out
// on purpose: pear rejects a return_to containing one.
export async function requireSession(): Promise<PearSession> {
  const session = await fetchSession();
  if (session) {
    return session;
  }
  window.location.href = signInUrl(location.pathname + location.search);
  return new Promise<never>(() => {});
}

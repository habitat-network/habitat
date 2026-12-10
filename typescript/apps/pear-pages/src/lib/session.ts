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

// The pear-pages URL (including the /ui base path) that signs the user in
// and comes back to returnTo, which must be a path starting with /ui/.
export function signInUrl(returnTo: string): string {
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

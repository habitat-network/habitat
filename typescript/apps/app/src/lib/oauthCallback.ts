import { redirect } from "@tanstack/react-router";
import { z } from "zod";
import type { OAuthRedirect } from "@/server/fns/auth";

// The OAuth callback routes: one per sign-in flow (see FLOWS in
// server/oauth.ts), so the route itself says which flow finished. Each
// passes the usual code/state/iss query to its flow's server function,
// which does the token exchange server-side. It's a server function rather
// than the route's own server handler so its session-cookie write rides on
// the server function response.

export const callbackSearch = z.record(z.string(), z.string());

// finishOAuth sends the browser on from a callback route: to wherever
// complete says, or back to /login with the error.
export async function finishOAuth(
  search: Record<string, string>,
  complete: (opts: {
    data: { params: Record<string, string> };
  }) => Promise<OAuthRedirect>,
): Promise<never> {
  if (search.error) {
    throw redirect({
      to: "/login",
      search: { error: search.error_description ?? search.error },
    });
  }
  let next: OAuthRedirect;
  try {
    next = await complete({ data: { params: search } });
  } catch (err) {
    throw redirect({
      to: "/login",
      search: {
        error: err instanceof Error ? err.message : "Sign-in failed",
      },
    });
  }
  throw redirect(next);
}

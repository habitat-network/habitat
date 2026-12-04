import { createFileRoute } from "@tanstack/react-router";
import { callbackSearch, finishOAuth } from "@/lib/oauthCallback";
import { completeSignIn } from "@/server/fns/auth";

// A member's sign-in returns here.
export const Route = createFileRoute("/oauth/callback")({
  validateSearch: callbackSearch,
  beforeLoad: ({ search }) => finishOAuth(search, completeSignIn),
});

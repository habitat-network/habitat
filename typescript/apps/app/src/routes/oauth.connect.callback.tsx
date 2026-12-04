import { createFileRoute } from "@tanstack/react-router";
import { callbackSearch, finishOAuth } from "@/lib/oauthCallback";
import { completeGroupConnect } from "@/server/fns/auth";

// An admin connecting a group returns here.
export const Route = createFileRoute("/oauth/connect/callback")({
  validateSearch: callbackSearch,
  beforeLoad: ({ search }) => finishOAuth(search, completeGroupConnect),
});

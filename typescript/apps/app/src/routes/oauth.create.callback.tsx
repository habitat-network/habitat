import { createFileRoute } from "@tanstack/react-router";
import { callbackSearch, finishOAuth } from "@/lib/oauthCallback";
import { completeGroupCreate } from "@/server/fns/auth";

// A member creating a group returns here.
export const Route = createFileRoute("/oauth/create/callback")({
  validateSearch: callbackSearch,
  beforeLoad: ({ search }) => finishOAuth(search, completeGroupCreate),
});

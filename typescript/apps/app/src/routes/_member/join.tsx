import { createFileRoute, redirect } from "@tanstack/react-router";

// Joining a group moved to the Organizations page, which also lists the
// member's invites.
export const Route = createFileRoute("/_member/join")({
  beforeLoad: () => {
    throw redirect({ to: "/organizations", replace: true });
  },
});

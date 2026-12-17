import { useMutation } from "@tanstack/react-query";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { useEffect, useRef } from "react";
import {
  EmptyState,
  PageBody,
  PageHeader,
} from "@/components/shell/PageHeader";
import { completeSlackConnection } from "@/server/fns/slackConnector";

// Where Slack sends the admin back after installing the group's Slack app.
// The admin, signed in here, finishes the connection with Slack's query:
// pear accepts it only from the member who started it.
export const Route = createFileRoute(
  "/_member/g/$org/connectors_/slack/callback",
)({
  component: SlackCallbackPage,
});

function SlackCallbackPage() {
  const { org } = Route.useParams();
  const navigate = useNavigate();
  const started = useRef(false);
  const complete = useMutation({
    mutationFn: (callback: string) =>
      completeSlackConnection({ data: { org, callback } }),
    onSuccess: () =>
      void navigate({ to: "/g/$org/connectors", params: { org } }),
  });
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    complete.mutate(window.location.search.replace(/^\?/, ""));
  }, [complete]);
  return (
    <>
      <PageHeader title="Connecting Slack" />
      <PageBody>
        {complete.isError ? (
          <EmptyState title="Couldn't connect Slack">
            {complete.error.message}
          </EmptyState>
        ) : (
          <EmptyState title="Finishing the connection">
            Slack sent you back; Habitat is saving the connection.
          </EmptyState>
        )}
      </PageBody>
    </>
  );
}

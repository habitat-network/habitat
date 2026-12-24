import { useSuspenseQuery } from "@tanstack/react-query";
import {
  SourceConnectorCard,
  type SourceConnectorLabels,
} from "@/components/connectors/SourceConnectorCard";
import { slackConnectorQuery } from "@/lib/queries/connectors";
import { linkSlackIdentities } from "@/server/fns/slackConnector";

const LABELS: SourceConnectorLabels = {
  title: "Slack",
  nextStep: {
    available:
      "Authorize the connectors above and install the Slack app into your workspace on Habitat's consent page.",
    unavailable:
      "Habitat has no Slack app for this organization yet. An admin adds the organization's own on Habitat's client page.",
  },
  webhook: {
    label: "Events Request URL",
    app: "Slack app",
    urlTestId: "slack-request-url",
    shared: "Habitat's Slack app delivers this workspace's events.",
  },
};

// The Slack connector: the admin authorizes the connectors and installs a
// Slack app into the workspace on pear's consent page (the org's own app or
// Habitat's, which pear keeps), then links the workspace's users to members.
export function SlackConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(slackConnectorQuery({ org }));
  return (
    <SourceConnectorCard
      source="slack"
      org={org}
      labels={LABELS}
      view={data}
      onLink={(identities) =>
        linkSlackIdentities({ data: { org, identities } })
      }
    />
  );
}

import { useSuspenseQuery } from "@tanstack/react-query";
import {
  SourceConnectorCard,
  type SourceConnectorLabels,
} from "@/components/connectors/SourceConnectorCard";
import { SyncNow } from "@/components/connectors/SyncNow";
import type { ListedConnector } from "@/lib/connectors";
import { sourceConnectorQuery } from "@/lib/queries/connectors";

type Source = "slack" | "github" | "drive";

const LABELS: Record<Source, SourceConnectorLabels> = {
  slack: {
    nextStep: {
      available:
        "Set up Slack above and install the Slack app into your workspace on Habitat's consent page.",
      unavailable:
        "Habitat has no Slack app for this organization yet. An admin adds the organization's own on Habitat's client page.",
    },
    webhook: {
      label: "Events Request URL",
      app: "Slack app",
      urlTestId: "slack-request-url",
      shared: "Habitat's Slack app delivers this workspace's events.",
    },
  },
  github: {
    nextStep: {
      available:
        "Set up GitHub above and install the GitHub App on your organization on Habitat's consent page.",
      unavailable:
        "Habitat has no GitHub App for this organization yet. An admin adds the organization's own on Habitat's client page.",
    },
    webhook: {
      label: "Webhook URL",
      app: "GitHub App",
      urlTestId: "github-webhook-url",
      shared: "Habitat's GitHub App delivers this organization's webhooks.",
    },
  },
  drive: {
    nextStep: {
      available:
        "Set up Google Drive above and sign in to Google as a Workspace admin on Habitat's consent page.",
      unavailable:
        "Habitat has no Google OAuth client for this organization yet. An admin adds the organization's own on Habitat's client page.",
    },
  },
};

// The Slack, GitHub and Google Drive connectors: the admin sets one up and, on
// pear's consent page, installs its app or signs in as an admin of the source
// (with the org's own app or Habitat's, which pear keeps). Then they link the
// source's users to members.
export function SourceConnector({
  org,
  source,
  listed,
}: {
  org: string;
  source: Source;
  listed: ListedConnector;
}) {
  const { data } = useSuspenseQuery(
    sourceConnectorQuery({ org, connector: source }),
  );
  return (
    <SourceConnectorCard
      source={source}
      org={org}
      labels={LABELS[source]}
      listed={listed}
      view={data}
      actions={
        source === "drive" && (
          <SyncNow
            org={org}
            connector="drive"
            done="Changes in Drive show up shortly."
          />
        )
      }
    />
  );
}

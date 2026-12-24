import { useSuspenseQuery } from "@tanstack/react-query";
import {
  SourceConnectorCard,
  type SourceConnectorLabels,
} from "@/components/connectors/SourceConnectorCard";
import { githubConnectorQuery } from "@/lib/queries/connectors";
import { linkGitHubIdentities } from "@/server/fns/githubConnector";

const LABELS: SourceConnectorLabels = {
  title: "GitHub",
  nextStep: {
    available:
      "Authorize the connectors above and install the GitHub App on your organization on Habitat's consent page.",
    unavailable:
      "Habitat has no GitHub App for this organization yet. An admin adds the organization's own on Habitat's client page.",
  },
  webhook: {
    label: "Webhook URL",
    app: "GitHub App",
    urlTestId: "github-webhook-url",
    shared: "Habitat's GitHub App delivers this organization's webhooks.",
  },
};

// The GitHub connector: the admin authorizes the connectors and installs a
// GitHub App on the organization on pear's consent page (the org's own App
// or Habitat's, which pear keeps), then links the organization's users to
// members.
export function GitHubConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(githubConnectorQuery({ org }));
  return (
    <SourceConnectorCard
      source="github"
      org={org}
      labels={LABELS}
      view={data}
      onLink={(identities) =>
        linkGitHubIdentities({ data: { org, identities } })
      }
    />
  );
}

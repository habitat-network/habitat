import { getConnectors, getReferenceConnector } from "@/server/fns/connectors";
import { getDriveConnector } from "@/server/fns/driveConnector";
import { getGitHubConnector } from "@/server/fns/githubConnector";
import { getGongConnector } from "@/server/fns/gongConnector";
import { getNotionConnector } from "@/server/fns/notionConnector";
import { getSalesforceConnector } from "@/server/fns/salesforceConnector";
import { getSlackConnector } from "@/server/fns/slackConnector";
import { serverFnQueryOptions } from "./serverFn";

// Each connector's state in a group: running, set up with no connection, set up
// but not started, or not set up.
export const connectorsQuery = serverFnQueryOptions(getConnectors, {
  queryKey: ({ org }) => ["connectors", "list", org],
});

// The reference connector's setup in a group: whether it runs, the
// source's users and how they are linked to members.
export const referenceConnectorQuery = serverFnQueryOptions(
  getReferenceConnector,
  { queryKey: ({ org }) => ["connectors", "reference", org] },
);

// The Slack connector's setup in a group.
export const slackConnectorQuery = serverFnQueryOptions(getSlackConnector, {
  queryKey: ({ org }) => ["connectors", "slack", org],
});

// The GitHub connector's setup in a group.
export const githubConnectorQuery = serverFnQueryOptions(getGitHubConnector, {
  queryKey: ({ org }) => ["connectors", "github", org],
});

// The Google Drive connector's setup in a group.
export const driveConnectorQuery = serverFnQueryOptions(getDriveConnector, {
  queryKey: ({ org }) => ["connectors", "drive", org],
});

// The Gong connector's setup in a group.
export const gongConnectorQuery = serverFnQueryOptions(getGongConnector, {
  queryKey: ({ org }) => ["connectors", "gong", org],
});

// The Notion connector in a group, as one member sees it: whether it runs,
// the member's own Notion connection, and who shared theirs.
export const notionConnectorQuery = serverFnQueryOptions(getNotionConnector, {
  queryKey: ({ org }) => ["connectors", "notion", org],
});

// The Salesforce connector in a group, as one member sees it: their own
// connection, and for who configures connectors also the orgs, objects and
// members.
export const salesforceConnectorQuery = serverFnQueryOptions(
  getSalesforceConnector,
  { queryKey: ({ org }) => ["connectors", "salesforce", org] },
);

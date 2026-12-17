import { getReferenceConnector } from "@/server/fns/connectors";
import { getSlackConnector } from "@/server/fns/slackConnector";
import { serverFnQueryOptions } from "./serverFn";

// The reference connector's setup in a group: whether it is added, the
// source's users and how they are linked to members.
export const referenceConnectorQuery = serverFnQueryOptions(
  getReferenceConnector,
  { queryKey: ({ org }) => ["connectors", "reference", org] },
);

// The Slack connector's setup in a group.
export const slackConnectorQuery = serverFnQueryOptions(getSlackConnector, {
  queryKey: ({ org }) => ["connectors", "slack", org],
});

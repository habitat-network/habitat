import {
  getConnectors,
  getGongConnector,
  getNotionConnector,
  getSalesforceConnector,
  getSourceConnector,
} from "@/server/fns/connectors";
import { serverFnQueryOptions } from "./serverFn";

// None of these is tried again by itself: a call that fails has waited for the
// service already, and the page has a button to try again.

// The connectors there are, and where each stands in a group.
export const connectorsQuery = serverFnQueryOptions(getConnectors, {
  queryKey: ({ org }) => ["connectors", "list", org],
  retry: false,
});

// The setup of a connector whose users are linked by hand: whether it runs, the
// source's users and how they are linked to members.
export const sourceConnectorQuery = serverFnQueryOptions(getSourceConnector, {
  queryKey: ({ org, connector }) => ["connectors", connector, org],
  retry: false,
});

// The Gong connector's setup in a group, and how far it is.
export const gongConnectorQuery = serverFnQueryOptions(getGongConnector, {
  queryKey: ({ org }) => ["connectors", "gong", org],
  retry: false,
});

// The Notion connector in a group, as one member sees it: whether it runs,
// the member's own Notion connection, and who shared theirs.
export const notionConnectorQuery = serverFnQueryOptions(getNotionConnector, {
  queryKey: ({ org }) => ["connectors", "notion", org],
  retry: false,
});

// The Salesforce connector in a group, as one member sees it: their own
// connection, and for who configures connectors also the orgs, objects and
// members.
export const salesforceConnectorQuery = serverFnQueryOptions(
  getSalesforceConnector,
  { queryKey: ({ org }) => ["connectors", "salesforce", org], retry: false },
);

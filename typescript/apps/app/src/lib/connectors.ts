import type { network } from "api";
import { pauseLine, USED_UP } from "./gongConnector";
import { pausedLine } from "./salesforceConnector";

// What the connectors page says of any connector. The service that runs them
// answers with facts, and the sentences are the app's.

export type ListedConnector = network.habitat.connector.list.Connector;

// The IDs this app has a section for. The service may list others.
export type SourceId = "slack" | "github" | "drive" | "gong" | "reference";
export type ConnectorId = SourceId | "notion" | "salesforce";

const STATUS_LABELS = {
  running: "Running",
  noConnection: "No connection",
  notStarted: "Not started",
  notSetUp: "Not set up",
  unknown: "Unknown",
};
export type ConnectorStatus = keyof typeof STATUS_LABELS;

export const isKnownStatus = (status: string): status is ConnectorStatus =>
  Object.hasOwn(STATUS_LABELS, status);

export const statusLabel = (status: string) =>
  STATUS_LABELS[isKnownStatus(status) ? status : "unknown"];

export const STATE_UNREADABLE = "Its state can't be read right now.";
export const UNREACHABLE = "Connectors can't be reached right now.";
export const SIGN_IN_AGAIN =
  "Sign in to Habitat again to use connectors: you signed in before Habitat asked for permission to use them.";
export const NOT_STOPPED =
  "The group's connectors couldn't be stopped, so it is still connected. Try again.";

// notRead is for what a connector tells of itself, beside parts of the page
// that can be shown all the same.
export const notRead = (name: string) =>
  `Habitat can't tell now how the ${name} connector is doing. Reload the page in a while.`;

// PROBLEMS is what can have gone wrong with a setup the admin just came back
// from, by the name the service puts on the URL:
//   - kept: the new grant can't run it, and it keeps its previous one;
//   - notGranted: the new grant can't run it, and it has none that can;
//   - noConnection: it got no connection to read with, which the admin
//     skipped at consent or their roles don't allow;
//   - notStarted: it has all it needs, but starting it failed;
//   - notAdmin: whoever set it up is no admin of the group;
//   - cancelled, failed: the setup did not get to its end.
export const PROBLEMS = [
  "kept",
  "notGranted",
  "noConnection",
  "notStarted",
  "notAdmin",
  "cancelled",
  "failed",
] as const;
export type SetupProblem = (typeof PROBLEMS)[number];

export function problemText(problem: SetupProblem, name: string): string {
  switch (problem) {
    case "kept":
      return `${name} wasn't granted everything it needs, so Habitat kept its existing authorization. Authorize it again, or ask an admin whose roles allow it.`;
    case "notGranted":
      return `${name} isn't running: your roles don't let you grant everything it needs. Ask an admin who can to set it up.`;
    case "noConnection":
      return `${name} isn't running: it has no connection. Set it up again and connect it, or ask an admin whose roles allow it.`;
    case "notStarted":
      return `${name} is authorized but couldn't be started. Try again.`;
    case "notAdmin":
      return "Only an admin of this group can set up a connector.";
    case "cancelled":
      return "Setup was cancelled. Nothing changed.";
    case "failed":
      return "Setup failed. Try again.";
  }
}

// waitsLine says why a sync asked for now reads nothing yet, or nothing if it
// does.
export function waitsLine(
  waits: network.habitat.connector.sync.Wait | undefined,
  now: number,
): string | undefined {
  if (!waits) return undefined;
  switch (waits.reason) {
    case "gongPause":
      return waits.until && pauseLine("gong", waits.until, now);
    case "pearPause":
      return waits.until && pauseLine("pear", waits.until, now);
    case "noRequestsLeft":
      return USED_UP;
    default:
      return pausedLine(waits.reason);
  }
}

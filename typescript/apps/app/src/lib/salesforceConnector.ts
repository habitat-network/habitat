import type {
  ChoiceRefused,
  SalesforceStatus,
} from "@habitat-network/connector-salesforce";
import { spanOf } from "./spanOf";

// What the connectors page says of the Salesforce connector: how far it got,
// how a member's own connection does, and what a choice of objects means.

const HOUR = 3_600_000;
const DAY = 24 * HOUR;
// The most hours a round may take (MAX_HOURS of the connector's schedule).
const MAX_HOURS = 12;

export const PICK_ORG = "Pick which Salesforce organization to mirror.";

const PAUSED: Record<NonNullable<SalesforceStatus["paused"]>, string> = {
  notAuthorized:
    "An admin needs to authorize the connectors again. Nothing has been removed.",
  budget:
    "Waiting: Habitat's share of Salesforce API calls is used up for now.",
  salesforceLimit:
    "Waiting: your organization has used most of its daily Salesforce API calls, and Habitat leaves the rest to other tools. " +
    "Access that can't be checked for a day or two is taken away until it can be.",
};

// syncWaits says why a sync asked for now reads nothing yet, if so.
export const syncWaits = ({ paused }: SalesforceStatus): string | undefined =>
  paused && PAUSED[paused];

// salesforceProgress says in a few sentences, for an admin, how far the
// connector got, and what keeps it from going on.
export function salesforceProgress(
  status: SalesforceStatus,
  now: number,
): string[] {
  if (status.org === undefined) return [];
  const waits = syncWaits(status);
  return [
    ...stateOf(status, now),
    ...(waits ? [waits] : []),
    ...errorsOf(status),
    ...callsOf(status),
  ];
}

function stateOf({ round, polledAt }: SalesforceStatus, now: number): string[] {
  if (!round) return ["The first load starts within a few minutes."];
  const isRunning = round.finishedAt === undefined;
  if (round.number === 1 && isRunning) {
    return [
      "The first load is under way. It may take a few days, and people see records as they arrive.",
    ];
  }
  const lines =
    polledAt === undefined
      ? []
      : [`Changes were last looked for ${spanOf(now - polledAt)} ago.`];
  const words = (ms: number) => spanOf(ms, 2 * DAY);
  const tooLong = `and should take ${MAX_HOURS} at most. Pick fewer objects.`;
  const runs = isRunning ? now - round.startedAt : 0;
  if (runs > MAX_HOURS * HOUR) {
    lines.push(
      `Checking who can see what has been under way for ${words(runs)}, ${tooLong}`,
    );
    return lines;
  }
  // The first round's time is that of the first load, not of a check.
  const { tookMs } = round;
  const isOfLoad = round.number - (isRunning ? 1 : 0) <= 1;
  if (tookMs !== undefined && !isOfLoad) {
    const took = `Checking who can see what took ${words(tookMs)} last time`;
    lines.push(tookMs > MAX_HOURS * HOUR ? `${took}, ${tooLong}` : `${took}.`);
  }
  return lines;
}

function errorsOf({ objects }: SalesforceStatus): string[] {
  const failed = objects.filter((o) => o.error);
  if (failed.length === 0) return [];
  const named = failed.slice(0, 5).map((o) => `${o.label} (${o.error})`);
  const more = failed.length - named.length;
  return [
    `Some objects had errors and are tried again: ${named.join(", ")}${more > 0 ? ` and ${more} more` : ""}.`,
  ];
}

function callsOf({ calls }: SalesforceStatus): string[] {
  if (calls.allowed === 0) return [];
  const [today, allowed] = [calls.today, calls.allowed].map((n) =>
    n.toLocaleString("en-US"),
  );
  return [
    `Habitat made ${today} of the ${allowed} Salesforce API calls it may make in 24 hours.`,
  ];
}

// ---- Connections ----

type Connection = SalesforceStatus["connections"][number];
export type ConnectionState = Pick<Connection, "state" | "error">;

// A newer connection of the member takes over from one that failed, so it
// says more; that one is to another org says the least.
const BEST_FIRST = ["reading", "waiting", "failed", "otherOrg"] as const;

// ownConnection is how the member's own connection does, the best one's if
// they have several. It holds nothing of the others'.
export function ownConnection(
  connections: Connection[],
  member: string,
): ConnectionState | null {
  const mine = connections.filter((c) => c.member === member);
  for (const state of BEST_FIRST) {
    const found = mine.find((c) => c.state === state);
    if (found) return { state, ...(found.error && { error: found.error }) };
  }
  return null;
}

// Salesforce answers so to someone whose profile lacks the permission.
// API_CURRENTLY_DISABLED is a trouble of its own, which passes.
const lacksApi = ({ state, error }: ConnectionState) =>
  state === "failed" && error === "API_DISABLED_FOR_ORG";

const codeOf = ({ error }: ConnectionState) =>
  error && error !== "Unknown" ? ` (${error})` : "";

// ownLine tells a member how their own connection does, and what to do.
export function ownLine(own: ConnectionState): string {
  if (lacksApi(own)) {
    return "Your Salesforce profile does not allow API access. Ask your Salesforce admin for the “API Enabled” permission.";
  }
  switch (own.state) {
    case "reading":
      return "Habitat reads with your Salesforce. You see the records and fields that Salesforce shows you.";
    case "waiting":
      return "Habitat is waiting to read with your Salesforce.";
    case "otherOrg":
      return "Your Salesforce is a different organization from the one mirrored here, so it is not read.";
    case "failed":
      return `Habitat could not read with your Salesforce${codeOf(own)}. It tries again by itself. If this stays so, connect your Salesforce again.`;
  }
}

// memberLabel is a member's connection in the admin's list.
export function memberLabel(connection: ConnectionState): string {
  if (lacksApi(connection)) return "No API access";
  switch (connection.state) {
    case "reading":
      return "Reading";
    case "waiting":
      return "Waiting";
    case "otherOrg":
      return "Another organization";
    case "failed":
      return `Not working${codeOf(connection)}`;
  }
}

// ---- The choice of org and objects ----

// orgLabel names an org where only its name stands: a sandbox has the name
// of the org it was copied from.
export const orgLabel = ({
  name,
  sandbox,
}: {
  name: string;
  sandbox: boolean;
}) => (sandbox ? `${name} (the sandbox)` : name);

export interface SalesforceObjectView {
  name: string;
  label: string;
  custom: boolean;
  chosen: boolean;
  // On when an org starts mirroring.
  standard: boolean;
}

// sortObjects puts the defaults first, then the others that are chosen, or
// nobody would find them among hundreds.
export function sortObjects(
  objects: SalesforceObjectView[],
): SalesforceObjectView[] {
  const rank = (o: SalesforceObjectView) => (o.standard ? 0 : o.chosen ? 1 : 2);
  return [...objects].sort(
    (a, b) => rank(a) - rank(b) || a.label.localeCompare(b.label, "en"),
  );
}

// takesLine says how long a round takes with the chosen objects. hours is 0
// while Salesforce has not said how many calls the org may make.
export function takesLine(hours: number): string | undefined {
  if (hours === 0) return undefined;
  const whole = Math.round(hours);
  const time =
    whole === 0
      ? "less than an hour"
      : `about ${whole} hour${whole === 1 ? "" : "s"}`;
  return `Checking who can see what takes ${time} with these objects.`;
}

// refusalLine says why the connector refused a choice.
export function refusalLine(
  reason: ChoiceRefused["reason"],
  objects: string[],
  hours = 0,
): string {
  switch (reason) {
    case "tooLong": {
      const whole = Math.max(Math.round(hours), MAX_HOURS + 1);
      return `These objects would take about ${whole} hours to check each time. Pick fewer: the limit is ${MAX_HOURS}.`;
    }
    case "tooLarge":
      return `Salesforce could not count the records of ${objects.join(", ")}. Leave them out, or try again later.`;
    case "notOffered":
      return `These can't be mirrored: ${objects.join(", ")}.`;
  }
}

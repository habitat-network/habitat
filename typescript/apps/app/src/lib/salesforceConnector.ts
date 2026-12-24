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

// What the page says when the connector itself could not be asked. Members
// see it too, so why that is stays in the log.
export const NOT_READ =
  "Habitat can't tell now how the Salesforce connector is doing. Reload the page in a while.";

const PAUSED: Record<NonNullable<SalesforceStatus["paused"]>, string> = {
  notAuthorized:
    "An admin needs to authorize the connectors again. Nothing has been removed.",
  budget:
    "Waiting: Habitat's share of Salesforce API calls is used up for now.",
  salesforceBusy:
    "Waiting: Salesforce asks Habitat to wait. It goes on by itself.",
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

function stateOf(status: SalesforceStatus, now: number): string[] {
  const { objects, isLoading, round, polledAt } = status;
  if (!objects.some((o) => o.chosen)) {
    return ["Nothing is mirrored until you choose objects and save them."];
  }
  if (!round) return ["The first load starts within a few minutes."];
  if (isLoading) {
    return [
      "Records are still being loaded. It may take a few days, and people see them as they arrive.",
    ];
  }
  const isRunning = round.finishedAt === undefined;
  const lines =
    polledAt === undefined
      ? []
      : [`Changes were last looked for ${spanOf(now - polledAt)} ago.`];
  const words = (ms: number) => spanOf(ms, 2 * DAY);
  const tooLong = `and should take ${MAX_HOURS} at most. Pick fewer objects.`;
  // Beside a load a round is slow, whatever is chosen.
  const runs = isRunning && !round.loads ? now - round.startedAt : 0;
  if (runs > MAX_HOURS * HOUR) {
    lines.push(
      `Checking who can see what has been under way for ${words(runs)}, ${tooLong}`,
    );
    return lines;
  }
  const { tookMs } = round;
  if (tookMs !== undefined) {
    const took = `Checking who can see what took ${words(tookMs)} last time`;
    lines.push(tookMs > MAX_HOURS * HOUR ? `${took}, ${tooLong}` : `${took}.`);
  }
  return lines;
}

// someOf names a few, as there can be hundreds.
function someOf(names: string[]): string {
  const some = names.slice(0, 5).join(", ");
  const more = names.length - 5;
  return more > 0 ? `${some} and ${more} more` : some;
}

function errorsOf({ objects }: SalesforceStatus): string[] {
  const failed = objects.filter((o) => o.error);
  if (failed.length === 0) return [];
  const named = failed.map((o) => `${o.label} (${o.error})`);
  return [`Some objects had errors and are tried again: ${someOf(named)}.`];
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

// What a member is sent of their own connection.
export interface OwnConnection extends ConnectionState {
  // Labels of objects that can't be read with it.
  failing?: string[];
  // There are others, which Salesforce may hide from the member. So neither
  // their names nor their errors are sent.
  failsOthers?: true;
}

// A newer connection of the member takes over from one that failed, so it
// says more; that one is to another org says the least.
const BEST_FIRST = ["reading", "waiting", "failed", "otherOrg"] as const;

// ownConnection is how the member's own connection does, the best one's if
// they have several. It holds nothing of the others'.
export function ownConnection(
  connections: Connection[],
  member: string,
): OwnConnection | null {
  const mine = connections.filter((c) => c.member === member);
  for (const state of BEST_FIRST) {
    const found = mine.find((c) => c.state === state);
    if (found) {
      const { error, failing = [] } = found;
      const known = failing.filter((o) => o.known).map((o) => o.label);
      return {
        state,
        ...(error && { error }),
        ...(known.length > 0 && { failing: known }),
        ...(known.length < failing.length && { failsOthers: true }),
      };
    }
  }
  return null;
}

// Salesforce answers so to someone whose profile lacks the permission.
// API_CURRENTLY_DISABLED is a trouble of its own, which passes.
const lacksApi = ({ state, error }: ConnectionState) =>
  state === "failed" && error === "API_DISABLED_FOR_ORG";

const codeOf = ({ error }: ConnectionState) =>
  error && error !== "Unknown" ? ` (${error})` : "";

// failsLine tells a member what can't be read with their connection.
function failsLine({ failing, failsOthers }: OwnConnection) {
  if (failing) {
    const others = failsOthers ? ", and some other objects" : "";
    return `Habitat can't read these with your Salesforce now: ${someOf(failing)}${others}.`;
  }
  return (
    failsOthers && "Habitat can't read some objects with your Salesforce now."
  );
}

// ownLine tells a member how their own connection does, and what to do.
// isLoading: many of the records are still to come.
export function ownLine(own: OwnConnection, isLoading = false): string {
  if (lacksApi(own)) {
    return "Your Salesforce profile does not allow API access. Ask your Salesforce admin for the “API Enabled” permission.";
  }
  const fails = failsLine(own);
  switch (own.state) {
    case "reading":
      if (fails) {
        const others = isLoading
          ? "Records of the others are still arriving: once they are here, you see those that Salesforce shows you."
          : "Of the others, you see the records and fields that Salesforce shows you.";
        return `Habitat reads with your Salesforce. ${fails} ${others}`;
      }
      return isLoading
        ? "Habitat reads with your Salesforce. Records are still arriving: once they are here, you see those that Salesforce shows you."
        : "Habitat reads with your Salesforce. You see the records and fields that Salesforce shows you.";
    case "waiting":
      return ["Habitat is waiting to read with your Salesforce.", fails]
        .filter(Boolean)
        .join(" ");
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

// The connector's own code (SHOWS_TOO_LITTLE in its objects.ts), where the
// others are Salesforce's. Named here too, as this file goes to the browser.
const WORDS: Record<string, string> = {
  SHOWS_TOO_LITTLE:
    "Salesforce does not show the fields that Habitat needs, such as SystemModstamp",
};

// failingLine tells an admin which objects can't be read with a member's
// connection, and why.
export function failingLine(failing: Connection["failing"]): string | null {
  if (!failing) return null;
  const named = failing.map((o) => `${o.label} (${WORDS[o.error] ?? o.error})`);
  return `Can't be read with it now: ${someOf(named)}.`;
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

interface OrgView {
  id: string;
  name: string;
  sandbox: boolean;
  members: number;
}

// orgChange is what picking an org on the page does: whether to ask first,
// as another's records go, and what is sent. Undefined when it is no change.
export function orgChange(
  view: { org: string | null; orgs: OrgView[] },
  picked: string | undefined,
) {
  const next = view.orgs.find((o) => o.id === picked && o.id !== view.org);
  if (!next) return undefined;
  return {
    next,
    asks: view.org !== null,
    send: { id: next.id, replaces: view.org },
  };
}

// The boxes that were ticked or unticked and not saved yet, by name, and
// the Salesforce org that the page showed then.
export interface BegunChoice {
  org: string;
  on: Record<string, boolean>;
}

// objectsChange is the choice of objects as the page shows it: what is
// ticked, what of the saved ones is not any more, whether to ask first, as
// records go, and what is sent. What was begun for another org is left out.
export function objectsChange(
  view: { org: string; objects: SalesforceObjectView[] },
  begun: BegunChoice | undefined,
) {
  const on = begun?.org === view.org ? begun.on : {};
  const isOn = (o: SalesforceObjectView) => on[o.name] ?? o.chosen;
  const chosen = view.objects.filter(isOn);
  const removed = view.objects.filter((o) => o.chosen && !isOn(o));
  return {
    chosen,
    removed,
    isChanged: view.objects.some((o) => isOn(o) !== o.chosen),
    asks: removed.length > 0,
    send: {
      mirrored: view.org,
      objects: chosen.map((o) => o.name),
      removes: removed.map((o) => o.name),
    },
  };
}

// takesLine says how long a round takes with the objects that were saved,
// while the page shows the Salesforce org they were saved for. hours is null
// while that is not known.
export function takesLine(
  saved: { org: string; hours: number | null } | undefined,
  shown: string,
): string | undefined {
  if (saved?.org !== shown) return undefined;
  const { hours } = saved;
  if (hours === null || hours === 0) return undefined;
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
    case "changed":
      return "Someone else changed what is mirrored meanwhile. Check it as it is now, and save again.";
  }
}

// defaultsLine says why nothing is mirrored though an org was picked.
export const defaultsLine = (why: string) =>
  `The usual objects were not chosen for you, so nothing is mirrored yet. ${why}`;

// defaultsRefused is that line for the org it was said of, for as long as
// it shows on the page with no object chosen.
export function defaultsRefused(
  picked: { org: string; refused: string | null } | undefined,
  view: { org: string | null; objects: { chosen: boolean }[] },
): string | undefined {
  if (picked?.org !== view.org || view.objects.some((o) => o.chosen)) {
    return undefined;
  }
  return picked.refused ?? undefined;
}

import type { GongStatus } from "@habitat-network/connector-gong";

// What the connectors page says of the Gong connector: how far it got, and
// how far back it mirrors calls.

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

// SINCE_CHOICES is how far back an admin can have calls mirrored. Without a
// choice the connector goes back a year.
export const SINCE_CHOICES = [
  { id: "3months", label: "Last 3 months", months: 3 },
  { id: "year", label: "Last year", months: 12 },
  { id: "2years", label: "Last 2 years", months: 24 },
  { id: "all", label: "Everything", months: undefined },
] as const;

export type SinceChoice = (typeof SINCE_CHOICES)[number]["id"];

// EARLIEST_SINCE is "everything": Gong has no calls from before.
export const EARLIEST_SINCE = "2015-01-01T00:00:00.000Z";

// sinceOf is the date a choice made now stands for.
export function sinceOf(choice: SinceChoice, now: number): string {
  const months = SINCE_CHOICES.find((c) => c.id === choice)?.months;
  if (months === undefined) return EARLIEST_SINCE;
  const date = new Date(now);
  const day = date.getUTCDate();
  date.setUTCMonth(date.getUTCMonth() - months);
  // That month has no such day, and the date went over into the next.
  if (date.getUTCDate() !== day) date.setUTCDate(0);
  return date.toISOString();
}

// choiceOf is the choice a date still stands for. The date stays while time
// goes on, so after a month its choice would no longer be true.
export function choiceOf(since: string, now: number): SinceChoice | undefined {
  const off = (id: SinceChoice) =>
    Math.abs(Date.parse(since) - Date.parse(sinceOf(id, now)));
  return SINCE_CHOICES.find(({ id }) => off(id) <= 31 * DAY)?.id;
}

// monthOf is a date's month as people write it: March 2026.
export const monthOf = (iso: string) =>
  new Date(iso).toLocaleDateString("en-US", {
    month: "long",
    year: "numeric",
    timeZone: "UTC",
  });

// spanOf is a time in words, rounded up.
function spanOf(ms: number): string {
  const [unit, name] =
    ms > DAY ? [DAY, "day"] : ms > HOUR ? [HOUR, "hour"] : [MINUTE, "minute"];
  const count = Math.max(1, Math.ceil(ms / unit));
  return `${count} ${name}${count === 1 ? "" : "s"}`;
}

// gongProgress says in a few sentences how far the connector got, and what
// keeps it from going on.
export function gongProgress(status: GongStatus, now: number): string[] {
  const problems = problemsOf(status, now);
  return [...stateOf(status, now, problems.length === 0), ...problems];
}

function stateOf(status: GongStatus, now: number, fine: boolean): string[] {
  const { since, backfilledTo, firstSyncDone, passes } = status;
  if (!firstSyncDone) {
    const goal = monthOf(since);
    if (!backfilledTo) {
      return [`First sync: no calls so far, going back to ${goal}`];
    }
    if (Date.parse(backfilledTo) > Date.parse(since)) {
      return [
        `First sync: calls back to ${monthOf(backfilledTo)} so far, going back to ${goal}`,
      ];
    }
    return [
      `First sync: calls back to ${goal} are here, some tasks may still be missing`,
    ];
  }
  // The check of every call.
  const { finishedAt, tookMs = 0 } = passes.find((p) => p.name === "all") ?? {};
  if (tookMs > DAY) {
    return [`Checking every call again takes ${spanOf(tookMs)}`];
  }
  // It begins once a day, so its end is never two days ago unless it fails.
  if (finishedAt !== undefined && now - finishedAt > 2 * DAY) {
    return [`Every call was last checked ${spanOf(now - finishedAt)} ago`];
  }
  if (!fine) return [];
  return finishedAt === undefined
    ? ["Up to date"]
    : ["Up to date. Every call is checked again once a day"];
}

function problemsOf(status: GongStatus, now: number): string[] {
  const { pause, passes, oldestTasksAt, held } = status;
  const lines: string[] = [];
  if (pause && pause.until > now) {
    const who = pause.by === "gong" ? "Gong" : "Habitat";
    lines.push(
      `${who} asked for a pause. The sync goes on in ${spanOf(pause.until - now)}`,
    );
  }
  if (passes.some((p) => p.noRequestsLeft)) {
    lines.push(
      "Today's requests to Gong are used up for some of the data. It goes on after midnight UTC",
    );
  }
  // They are due after a day, and with few of them read within hours.
  if (oldestTasksAt !== undefined && now - oldestTasksAt > 2 * DAY) {
    lines.push(
      `Some tasks were last checked ${spanOf(now - oldestTasksAt)} ago`,
    );
  }
  if (held) {
    const one = held.spaces === 1;
    lines.push(
      `${held.spaces} ${one ? "space has" : "spaces have"} had nothing new for ${spanOf(now - held.since)}: ` +
        `Habitat has not yet changed who can read ${one ? "it" : "them"}`,
    );
  }
  // The same failure often stops several kinds of data.
  const errors = new Set(passes.flatMap((p) => p.error ?? []));
  for (const error of errors) {
    // Errors about Gong's answers name the path asked for; others are
    // Habitat's.
    lines.push(
      error.startsWith("gong /")
        ? `Gong refused a request: ${error}`
        : `Something went wrong and is tried again: ${error}`,
    );
  }
  return lines;
}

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

// spanOf is a time in words, rounded up. daysFrom is from how long on it is
// in days.
function spanOf(ms: number, daysFrom = DAY): string {
  const [unit, name] =
    ms > daysFrom
      ? [DAY, "day"]
      : ms > HOUR
        ? [HOUR, "hour"]
        : [MINUTE, "minute"];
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
  const { since, backfilledTo, firstSyncDone, olderCalls, passes } = status;
  if (!firstSyncDone) {
    const goal = monthOf(since);
    // That tells only of older months. Recent calls come before them, and may
    // be here already.
    if (!backfilledTo) {
      return [`First sync: recent calls first, going back to ${goal}`];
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
  if (
    olderCalls &&
    backfilledTo &&
    Date.parse(backfilledTo) > Date.parse(since)
  ) {
    return [
      `Fetching older calls: back to ${monthOf(backfilledTo)} so far, going back to ${monthOf(since)}`,
    ];
  }
  // The check of every call. It begins once a day, or once the last one
  // ended, so its end is never a day longer ago than that unless it fails.
  const { finishedAt, tookMs = 0 } = passes.find((p) => p.name === "all") ?? {};
  const ago = finishedAt === undefined ? 0 : now - finishedAt;
  if (ago > Math.max(DAY, tookMs) + DAY) {
    return [`Every call was last checked ${spanOf(ago)} ago`];
  }
  if (tookMs > DAY) {
    return [`Checking every call again takes ${spanOf(tookMs)}`];
  }
  if (!fine) return [];
  if (finishedAt === undefined) return ["Up to date"];
  // It does not take the same time every day.
  return ago > DAY + HOUR
    ? [`Up to date. Every call was last checked ${spanOf(ago, 2 * DAY)} ago`]
    : ["Up to date. Every call is checked again once a day"];
}

// unlinkedLine counts the users who read nothing, as no member is linked to
// them.
export function unlinkedLine(
  users: { id: string }[],
  identities: Record<string, string>,
): string | undefined {
  const count = users.filter(({ id }) => !identities[id]).length;
  if (count === 0) return undefined;
  return `Not linked to a member, so reading nothing: ${count} of ${users.length} Gong users`;
}

const USED_UP =
  "Today's requests to Gong are used up for some of the data. It goes on after midnight UTC";

function pauseOf({ pause }: GongStatus, now: number): string[] {
  if (!pause || pause.until <= now) return [];
  const who = pause.by === "gong" ? "Gong" : "Habitat";
  return [
    `${who} asked for a pause. The sync goes on in ${spanOf(pause.until - now)}`,
  ];
}

// syncWaits says why a sync asked for now reads nothing yet, if so.
export function syncWaits(status: GongStatus, now: number): string | undefined {
  const [pause] = pauseOf(status, now);
  if (pause) return pause;
  // What syncNow of the connector asks for.
  const used = status.passes.some(
    (p) => p.noRequestsLeft && (p.name === "people" || p.name === "recent"),
  );
  return used ? USED_UP : undefined;
}

function problemsOf(status: GongStatus, now: number): string[] {
  const { passes, oldestTasksAt, held } = status;
  const lines = pauseOf(status, now);
  if (passes.some((p) => p.noRequestsLeft)) lines.push(USED_UP);
  // Whoever lost their access in Gong since then still reads here. When Gong
  // limits requests that leaves no error, so only the time tells.
  const read = passes.find((p) => p.name === "people")?.finishedAt;
  if (read !== undefined && now - read > 6 * HOUR) {
    lines.push(
      `Who may see what was last read ${spanOf(now - read, 2 * DAY)} ago`,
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
  const refused = passes.some((p) => p.refused);
  if (refused) {
    lines.push(
      "Habitat can no longer use the Gong connection. Authorize the connectors above again.",
    );
  }
  // The same failure often stops several kinds of data, and one kind can
  // have several.
  const errors = new Set(
    passes.flatMap((p) =>
      p.refused || !p.error ? [] : p.error.split(/; (?=gong \/)/),
    ),
  );
  for (const error of errors) lines.push(`${blameOf(error)}: ${error}`);
  // Gong answers so when the connection has ended, or lacks a scope.
  const unauthorized = [...errors].some((e) => /^gong \S+: HTTP 401/.test(e));
  if (unauthorized && !refused) {
    lines.push(
      "Gong does not accept the connection for this. Authorize the connectors above again.",
    );
  }
  return lines;
}

// Errors about Gong's answers name the path asked for; others are Habitat's.
function blameOf(error: string): string {
  if (!error.startsWith("gong /")) {
    return "Something went wrong and is tried again";
  }
  return /^gong \S+: HTTP 4\d\d/.test(error)
    ? "Gong refused a request"
    : "Gong did not answer as expected";
}

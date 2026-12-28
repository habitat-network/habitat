import type { DatetimeString } from "@atproto/syntax";
import { describe, expect, it } from "vitest";
import {
  isKnownStatus,
  PROBLEMS,
  problemText,
  statusLabel,
  waitsLine,
} from "@/lib/connectors";

const NOW = Date.parse("2026-12-20T12:00:00Z");
const MINUTE = 60_000;
const iso = (ms: number) => new Date(ms).toISOString() as DatetimeString;

describe("a connector's status", () => {
  it("has a name on the page", () => {
    expect(
      ["running", "noConnection", "notStarted", "notSetUp", "unknown"].map(
        statusLabel,
      ),
    ).toEqual([
      "Running",
      "No connection",
      "Not started",
      "Not set up",
      "Unknown",
    ]);
  });

  it("may be one that is new to this app", () => {
    expect(statusLabel("resting")).toBe("Unknown");
    expect(isKnownStatus("resting")).toBe(false);
    // Not what every object has.
    expect(isKnownStatus("constructor")).toBe(false);
  });
});

it("says what went wrong with a setup", () => {
  expect(PROBLEMS.map((p) => problemText(p, "Slack"))).toEqual([
    "Slack wasn't granted everything it needs, so Habitat kept its existing authorization. Authorize it again, or ask an admin whose roles allow it.",
    "Slack isn't running: your roles don't let you grant everything it needs. Ask an admin who can to set it up.",
    "Slack isn't running: it has no connection. Set it up again and connect it, or ask an admin whose roles allow it.",
    "Slack is authorized but couldn't be started. Try again.",
    "Only an admin of this group can set up a connector.",
    "Setup was cancelled. Nothing changed.",
    "Setup failed. Try again.",
  ]);
});

describe("a sync that has to wait", () => {
  const line = (reason: string, until?: number) =>
    waitsLine(
      { reason, ...(until !== undefined && { until: iso(until) }) },
      NOW,
    );

  it("says who asked for a pause, and how long it still is", () => {
    expect(line("gongPause", NOW + 9.5 * MINUTE)).toBe(
      "Gong asked for a pause. The sync goes on in 10 minutes",
    );
    expect(line("pearPause", NOW + MINUTE)).toBe(
      "Habitat asked for a pause. The sync goes on in 1 minute",
    );
  });

  it("still says who asked when it isn't known for how long", () => {
    expect(line("gongPause")).toBe("Gong asked for a pause.");
    expect(line("pearPause")).toBe("Habitat asked for a pause.");
  });

  it("says nothing of a pause that is over, or of none", () => {
    expect(line("gongPause", NOW)).toBeUndefined();
    expect(waitsLine(undefined, NOW)).toBeUndefined();
  });

  it("says what else it waits for", () => {
    expect(line("noRequestsLeft")).toMatch(/requests/);
    expect(line("notAuthorized")).toBe(
      "An admin needs to authorize Salesforce again. Nothing has been removed.",
    );
    expect(line("salesforceBusy")).toBe(
      "Waiting: Salesforce asks Habitat to wait. It goes on by itself.",
    );
    expect(line("fullMoon")).toBe("Waiting. It goes on by itself.");
  });
});

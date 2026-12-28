import type { DatetimeString, DidString } from "@atproto/syntax";
import { describe, expect, it } from "vitest";
import {
  memberLabel,
  notSavedLine,
  orgLabel,
  defaultsLine,
  defaultsRefused,
  objectsChange,
  orgChange,
  ownLine,
  failingLine,
  pausedLine,
  PICK_ORG,
  refusalLine,
  salesforceAdminView,
  salesforceProgress,
  type SalesforceStatus,
  sortObjects,
  takesLine,
  UNSURE_SAVED,
} from "@/lib/salesforceConnector";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const NOW = Date.parse("2026-12-20T12:00:00Z");
const iso = (ms: number) => new Date(ms).toISOString() as DatetimeString;

const status = (over: Partial<SalesforceStatus> = {}): SalesforceStatus => ({
  orgs: [{ id: "00D1", name: "Acme", sandbox: false, members: 2 }],
  org: "00D1",
  objects: [
    {
      name: "Case",
      label: "Case",
      custom: false,
      chosen: true,
      standard: false,
    },
  ],
  connections: [],
  isLoading: false,
  round: {
    loads: false,
    startedAt: iso(NOW - 50 * MINUTE),
    finishedAt: iso(NOW - 20 * MINUTE),
    tookMs: 30 * MINUTE,
  },
  polledAt: iso(NOW - 5 * MINUTE),
  calls: { today: 1234, allowed: 20_000 },
  ...over,
});
const progress = (over: Partial<SalesforceStatus> = {}) =>
  salesforceProgress(status(over), NOW);

const LOOKED = "Changes were last looked for 5 minutes ago.";
const CALLS =
  "Habitat made 1,234 of the 20,000 Salesforce API calls it may make in 24 hours.";
const LOADING =
  "Records are still being loaded. It may take a few days, and people see them as they arrive.";

describe("salesforceProgress", () => {
  it("says when changes were looked for, how long a round took, and the calls", () => {
    expect(progress()).toEqual([
      LOOKED,
      "Checking who can see what took 30 minutes last time.",
      CALLS,
    ]);
  });

  it("says nothing before an org is picked", () => {
    expect(progress({ org: undefined, round: undefined })).toEqual([]);
    expect(PICK_ORG).toBe("Pick which Salesforce organization to mirror.");
  });

  it("says that nothing is mirrored before objects are chosen", () => {
    const objects = [
      {
        name: "Case",
        label: "Case",
        custom: false,
        chosen: false,
        standard: false,
      },
    ];
    const calls = { today: 0, allowed: 0 };
    expect(progress({ calls, objects, round: undefined })).toEqual([
      "Nothing is mirrored until you choose objects and save them.",
    ]);
  });

  it("says that a load takes long, and never advises then", () => {
    const calls = { today: 0, allowed: 0 };
    expect(progress({ calls, round: undefined, isLoading: true })).toEqual([
      "The first load starts within a few minutes.",
    ]);
    // Of the org, or of an object that was added when all else was there.
    const round = { loads: true, startedAt: iso(NOW - 2 * DAY) };
    expect(progress({ calls, round, isLoading: true })).toEqual([LOADING]);
    const ended = { ...round, finishedAt: iso(NOW - DAY) };
    expect(progress({ calls, round: ended, isLoading: true })).toEqual([
      LOADING,
    ]);
  });

  it("does not advise for a round in which some records were loaded", () => {
    const round = { loads: true, startedAt: iso(NOW - 20 * HOUR) };
    expect(progress({ round })).toEqual([LOOKED, CALLS]);
    // The connector gives no time of such a round once it ended.
    expect(progress({ round: { ...round, finishedAt: iso(NOW) } })).toEqual([
      LOOKED,
      CALLS,
    ]);
  });

  it("advises fewer objects when the last round took over 12 hours", () => {
    const round = (tookMs: number) => ({
      loads: false,
      startedAt: iso(NOW - tookMs),
      finishedAt: iso(NOW),
      tookMs,
    });
    const line =
      "Checking who can see what took 15 hours last time, and should take 12 at most. Pick fewer objects.";
    expect(progress({ round: round(14.5 * HOUR) })).toContain(line);
    expect(progress({ round: round(12 * HOUR) }).join()).not.toMatch(/fewer/);
    // Also while the next one runs.
    const next = {
      loads: false,
      startedAt: iso(NOW - HOUR),
      tookMs: 14.5 * HOUR,
    };
    expect(progress({ round: next })).toContain(line);
  });

  it("advises it too when a round has been under way for longer than that", () => {
    const round = {
      loads: false,
      startedAt: iso(NOW - 30 * HOUR),
      tookMs: 14 * HOUR,
    };
    expect(progress({ round }).filter((l) => /fewer/.test(l))).toEqual([
      "Checking who can see what has been under way for 30 hours, and should take 12 at most. Pick fewer objects.",
    ]);
    const short = { ...round, startedAt: iso(NOW - 12 * HOUR), tookMs: HOUR };
    expect(progress({ round: short }).join()).not.toMatch(/fewer/);
  });

  it("says why it waits", () => {
    expect(progress({ paused: "notAuthorized" })).toContain(
      "An admin needs to authorize Salesforce again. Nothing has been removed.",
    );
    expect(progress({ paused: "budget" })).toContain(
      "Waiting: Habitat's share of Salesforce API calls is used up for now.",
    );
    expect(progress({ paused: "salesforceLimit" })).toContain(
      "Waiting: your organization has used most of its daily Salesforce API calls, and Habitat leaves the rest to other tools. Access that can't be checked for a day or two is taken away until it can be.",
    );
    // Not that the calls are used up: nobody knows that.
    expect(progress({ paused: "salesforceBusy" })).toContain(
      "Waiting: Salesforce asks Habitat to wait. It goes on by itself.",
    );
    // Also during a load, which waits for its share again and again.
    const loading = {
      paused: "budget",
      isLoading: true,
      round: { loads: true, startedAt: iso(NOW - HOUR) },
    } as const;
    expect(progress(loading)[0]).toBe(LOADING);
    expect(progress(loading)).toHaveLength(3);
  });

  it("names the objects that had errors, but not hundreds of them", () => {
    const objects = Array.from({ length: 7 }, (_, i) => ({
      name: `O${i}__c`,
      label: `Thing ${i}`,
      custom: true,
      chosen: true,
      standard: false,
      ...(i > 0 ? { error: `HTTP 50${i}` } : {}),
    }));
    expect(progress({ objects: objects.slice(0, 3) })).toContain(
      "Some objects had errors and are tried again: Thing 1 (HTTP 501), Thing 2 (HTTP 502).",
    );
    expect(progress({ objects })).toContain(
      "Some objects had errors and are tried again: Thing 1 (HTTP 501), Thing 2 (HTTP 502), Thing 3 (HTTP 503), Thing 4 (HTTP 504), Thing 5 (HTTP 505) and 1 more.",
    );
  });
});

describe("a member's own connection", () => {
  it("does not promise them records that have yet to arrive", () => {
    const reading = { state: "reading" } as const;
    expect(ownLine(reading, false)).toBe(
      "Habitat reads with your Salesforce. You see the records and fields that Salesforce shows you.",
    );
    expect(ownLine(reading, true)).toBe(
      "Habitat reads with your Salesforce. Records are still arriving: once they are here, you see those that Salesforce shows you.",
    );
  });

  it("is told which objects cannot be read with it, and no more of them", () => {
    const failing = ["Event", "Case"];
    const line =
      "Habitat can't read these with your Salesforce now: Event, Case.";
    const reading = { state: "reading", failing } as const;
    expect(ownLine(reading)).toBe(
      `Habitat reads with your Salesforce. ${line} Of the others, you see the records and fields that Salesforce shows you.`,
    );
    expect(ownLine(reading, true)).toBe(
      `Habitat reads with your Salesforce. ${line} Records of the others are still arriving: once they are here, you see those that Salesforce shows you.`,
    );
    // Nothing else is mirrored, say.
    expect(ownLine({ state: "waiting", failing })).toBe(
      `Habitat is waiting to read with your Salesforce. ${line}`,
    );
  });

  it("is told only that there are some of which Salesforce may not tell them", () => {
    const alone = { state: "reading", failsOthers: true } as const;
    expect(ownLine(alone)).toBe(
      "Habitat reads with your Salesforce. Habitat can't read some objects with your Salesforce now. Of the others, you see the records and fields that Salesforce shows you.",
    );
    const both = {
      state: "waiting",
      failing: ["Event"],
      failsOthers: true,
    } as const;
    expect(ownLine(both)).toBe(
      "Habitat is waiting to read with your Salesforce. Habitat can't read these with your Salesforce now: Event, and some other objects.",
    );
  });

  it("has the objects that cannot be read with it named for the admin", () => {
    expect(failingLine(undefined)).toBeNull();
    const event = { label: "Event", error: "INVALID_FIELD", known: true };
    // Also those of which the member is not told the name.
    const secret = { label: "Secret", error: "HTTP 503", known: false };
    expect(failingLine([secret, event])).toBe(
      "Can't be read with it now: Secret (HTTP 503), Event (INVALID_FIELD).",
    );
    const bare = { label: "Bare", error: "SHOWS_TOO_LITTLE", known: true };
    expect(failingLine([event, bare])).toBe(
      "Can't be read with it now: Event (INVALID_FIELD), Bare (Salesforce does not show the fields that Habitat needs, such as SystemModstamp).",
    );
    const many = Array.from({ length: 7 }, (_, i) => ({
      label: `Thing ${i}`,
      error: "HTTP 500",
      known: true,
    }));
    expect(failingLine(many)).toMatch(/Thing 4 \(HTTP 500\) and 2 more\.$/);
    // For the member too.
    expect(
      ownLine({ state: "waiting", failing: many.map((o) => o.label) }),
    ).toMatch(/Thing 4 and 2 more\.$/);
  });

  it("is told what to do about it", () => {
    expect(ownLine({ state: "otherOrg" })).toBe(
      "Your Salesforce is a different organization from the one mirrored here, so it is not read.",
    );
    const api =
      "Your Salesforce profile does not allow API access. Ask your Salesforce admin for the “API Enabled” permission.";
    expect(ownLine({ state: "failed", error: "API_DISABLED_FOR_ORG" })).toBe(
      api,
    );
    // Salesforce's own trouble, or a session that ended, are something else.
    for (const error of [
      "API_CURRENTLY_DISABLED",
      "INVALID_SESSION_ID",
      "HTTP 500",
    ]) {
      expect(ownLine({ state: "failed", error })).toBe(
        `Habitat could not read with your Salesforce (${error}). It tries again by itself. If this stays so, connect your Salesforce again.`,
      );
    }
    expect(ownLine({ state: "failed", error: "Unknown" })).toMatch(
      /^Habitat could not read with your Salesforce\. /,
    );
  });

  it("goes on with a state or a pause that is new to this app", () => {
    expect(ownLine({ state: "asleep" })).toBe(
      "Habitat can't tell now how it reads with your Salesforce.",
    );
    expect(memberLabel({ state: "asleep" })).toBe("Unknown");
    expect(pausedLine("asleep")).toBe("Waiting. It goes on by itself.");
  });

  it("is named for the admin", () => {
    expect(memberLabel({ state: "reading" })).toBe("Reading");
    expect(memberLabel({ state: "waiting" })).toBe("Waiting");
    expect(memberLabel({ state: "otherOrg" })).toBe("Another organization");
    expect(
      memberLabel({ state: "failed", error: "API_DISABLED_FOR_ORG" }),
    ).toBe("No API access");
    expect(memberLabel({ state: "failed", error: "HTTP 500" })).toBe(
      "Not working (HTTP 500)",
    );
  });
});

describe("the choice of objects", () => {
  it("says how long a round takes with them, once that is known", () => {
    const line = (hours: number | null) =>
      takesLine({ org: "00D1", hours }, "00D1");
    expect(line(3)).toBe(
      "Checking who can see what takes about 3 hours with these objects.",
    );
    expect(line(1)).toBe(
      "Checking who can see what takes about 1 hour with these objects.",
    );
    // Under half an hour.
    expect(line(0)).toBe(
      "Checking who can see what takes less than an hour with these objects.",
    );
    expect(line(null)).toBeUndefined();
  });

  it("says it only of the org it was saved for", () => {
    const saved = { org: "00D1", hours: 3 };
    expect(takesLine(saved, "00D1")).toBeDefined();
    expect(takesLine(saved, "00D2")).toBeUndefined();
    expect(takesLine(undefined, "00D1")).toBeUndefined();
  });

  it("says why the usual objects were not chosen until some are, and of that org", () => {
    const refused = { org: "00D1", refused: "Too many." };
    const view = (org: string, chosen: boolean) => ({
      org,
      objects: [{ chosen: false }, { chosen }],
    });
    expect(defaultsRefused(refused, view("00D1", false))).toBe("Too many.");
    expect(defaultsRefused(refused, view("00D1", true))).toBeUndefined();
    expect(defaultsRefused(refused, view("00D2", false))).toBeUndefined();
    expect(defaultsRefused(undefined, view("00D1", false))).toBeUndefined();
  });

  it("says why it was refused", () => {
    expect(refusalLine({ reason: "tooLong", objects: [], hours: 15 })).toBe(
      "These objects would take about 15 hours to check each time. Pick fewer: the limit is 12.",
    );
    // Not "about 12 hours, and the limit is 12".
    expect(
      refusalLine({ reason: "tooLong", objects: [], hours: 12 }),
    ).toContain("about 13 hours");
    expect(refusalLine({ reason: "tooLarge", objects: ["Case", "Lead"] })).toBe(
      "Salesforce could not count the records of Case, Lead. Leave them out, or try again later.",
    );
    expect(refusalLine({ reason: "notOffered", objects: ["FeedItem"] })).toBe(
      "These can't be mirrored: FeedItem.",
    );
    expect(refusalLine({ reason: "changed", objects: [] })).toBe(
      "Someone else changed what is mirrored meanwhile. Check it as it is now, and save again.",
    );
    expect(
      defaultsLine(refusalLine({ reason: "tooLong", objects: [], hours: 15 })),
    ).toBe(
      "The organization is picked, but the usual objects were not chosen for you, so nothing is mirrored yet. These objects would take about 15 hours to check each time. Pick fewer: the limit is 12.",
    );
  });

  it.each([
    ["noOrg", PICK_ORG],
    [
      "orgGone",
      "No shared connection belongs to that Salesforce organization any more.",
    ],
    ["notCounted", "The records could not be counted now. Try again later."],
    // One that is new to this app.
    ["fullMoon", "Habitat can't mirror this now. Try again later."],
  ] as const)("says why it was refused: %s", (reason, line) => {
    expect(refusalLine({ reason, objects: [] })).toBe(line);
  });

  it("does not claim that nothing was saved when nobody knows", () => {
    expect(notSavedLine("Pick fewer.")).toBe("Not saved. Pick fewer.");
    expect(notSavedLine(UNSURE_SAVED)).toBe(UNSURE_SAVED);
  });

  it("tells a sandbox from the org it is a copy of, which has the same name", () => {
    expect(orgLabel({ name: "Acme", sandbox: false })).toBe("Acme");
    expect(orgLabel({ name: "Acme", sandbox: true })).toBe(
      "Acme (the sandbox)",
    );
  });

  it("lists the defaults first, then what is chosen, then the rest", () => {
    const object = (label: string, over = {}) => ({
      name: label,
      label,
      custom: false,
      chosen: false,
      standard: false,
      ...over,
    });
    const all = [
      object("Asset"),
      object("Zebra", { chosen: true }),
      object("Lead", { standard: true }),
      object("Account", { standard: true, chosen: true }),
      object("Badge"),
    ];
    expect(sortObjects(all).map((o) => o.label)).toEqual([
      "Account",
      "Lead",
      "Zebra",
      "Asset",
      "Badge",
    ]);
  });
});

// What the card asks before it sends a choice, and what it sends.
describe("a change of the choice", () => {
  const acme = { id: "00D1", name: "Acme", sandbox: false, members: 2 };
  const copy = { id: "00D2", name: "Acme", sandbox: true, members: 1 };
  const orgs = [acme, copy];

  it("of the org asks before another's records go, and not for the first", () => {
    expect(orgChange({ org: null, orgs }, undefined)).toBeUndefined();
    expect(orgChange({ org: "00D1", orgs }, "00D1")).toBeUndefined();
    expect(orgChange({ org: null, orgs }, "00D2")).toEqual({
      next: copy,
      asks: false,
      send: { id: "00D2", replaces: null },
    });
    expect(orgChange({ org: "00D1", orgs }, "00D2")).toEqual({
      next: copy,
      asks: true,
      send: { id: "00D2", replaces: "00D1" },
    });
    // Its last connection went since.
    expect(orgChange({ org: "00D1", orgs: [acme] }, "00D2")).toBeUndefined();
  });

  const object = (name: string, chosen: boolean) => ({
    ...{ name, label: `The ${name}`, custom: false, standard: false },
    chosen,
  });
  const view = {
    org: "00D1",
    objects: [
      object("Case", true),
      object("Lead", true),
      object("Asset", false),
    ],
  };

  it("of objects asks when some go, and names the org and all that go", () => {
    const { asks, removed, isChanged, send } = objectsChange(view, {
      org: "00D1",
      on: { Lead: false, Asset: true },
    });
    expect(asks).toBe(true);
    expect(isChanged).toBe(true);
    expect(removed.map((o) => o.label)).toEqual(["The Lead"]);
    expect(send).toEqual({
      mirrored: "00D1",
      objects: ["Case", "Asset"],
      removes: ["Lead"],
    });
  });

  it("of objects does not ask when some are only added", () => {
    const change = objectsChange(view, { org: "00D1", on: { Asset: true } });
    expect(change).toMatchObject({ asks: false, isChanged: true });
    expect(change.send).toEqual({
      mirrored: "00D1",
      objects: ["Case", "Lead", "Asset"],
      removes: [],
    });
  });

  it("of objects is none when a box is ticked back, or was for another org", () => {
    for (const begun of [
      undefined,
      { org: "00D1", on: { Lead: true, Asset: false } },
      { org: "00D2", on: { Lead: false, Asset: true } },
    ]) {
      expect(objectsChange(view, begun)).toMatchObject({
        asks: false,
        isChanged: false,
        send: { objects: ["Case", "Lead"], removes: [] },
      });
    }
  });
});

it("shows an admin whose connection does how, and the objects in order", () => {
  const member = "did:plc:ann" as DidString;
  const object = { custom: false, chosen: true, standard: false };
  const view = salesforceAdminView(
    status({
      org: undefined,
      objects: [
        { ...object, name: "Asset", label: "Asset", error: "HTTP 500" },
        { ...object, name: "Lead", label: "Lead", standard: true },
      ],
      connections: [
        { member, userName: "Ann", state: "reading" },
        {
          member,
          state: "otherOrg",
          failing: [{ label: "Event", error: "INVALID_FIELD", known: false }],
        },
      ],
    }),
    NOW,
  );
  expect(view).toEqual({
    org: null,
    orgs: [{ id: "00D1", name: "Acme", sandbox: false, members: 2 }],
    objects: [
      { ...object, name: "Lead", label: "Lead", standard: true },
      { ...object, name: "Asset", label: "Asset" },
    ],
    members: [
      { did: member, user: "Ann", label: "Reading", failing: null },
      {
        did: member,
        user: null,
        label: "Another organization",
        failing: "Can't be read with it now: Event (INVALID_FIELD).",
      },
    ],
    progress: [],
  });
});

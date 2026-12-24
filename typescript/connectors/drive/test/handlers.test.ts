import { describe, expect, it } from "vitest";

import {
  ConnectionUnavailable,
  type Did,
  type SourceFetch,
} from "@habitat-network/connector-sdk";
import { Harness } from "@habitat-network/connector-testkit";

import {
  crawlStart,
  DRIVE_COLLECTION,
  DRIVE_SPACE_TYPE,
  driveConnector,
  FILE_COLLECTION,
  FILE_SPACE_TYPE,
  FOLDER_COLLECTION,
  FOLDER_SPACE_TYPE,
  GROUP_COLLECTION,
  GROUP_SPACE_TYPE,
  identitiesMatch,
  identitiesSet,
  identitiesSpace,
  identityRkey,
  IDENTITY_COLLECTION,
  MEMBER_EMAIL_COLLECTION,
  METADATA_SPACE_TYPE,
  pollChanges,
  suggestIdentities,
  type DriveBody,
  type Work,
} from "../src/handlers.ts";
import { FakeDrive } from "../src/testing/fake-drive.ts";

const SEEDS = [1, 2, 3, 42];
const GROUP: Did = "did:plc:group";
const did = (name: string): Did => `did:plc:${name}`;
const NAMES = ["admin", "alice", "bob", "carol", "dave", "erin"];
const MEMBERS = NAMES.map(did);
const emailOf = (name: string) => `${name}@example.com`;

interface Org {
  d: FakeDrive;
  /** Name → item or shared drive id. */
  i: Record<string, string>;
  /** Name → group email. */
  g: Record<string, string>;
}

/**
 * Users: admin (the connection's), alice, bob, carol, dave, erin (unmapped).
 * Groups: eng (alice, bob), staff (eng, carol).
 * My Drive: projects (shared with alice) holding plan (as projects),
 * secret (also bob), and archive (also staff) holding old; memo (the
 * domain), link (anyone), external (another domain). carolNotes is
 * carol's, shared with the admin, in a folder the admin cannot see.
 * daveDiary is dave's alone: the admin cannot see it. erinDoc is shared
 * with erin.
 * Shared drive team (admin organizer, eng): docs holding spec; top at its
 * root; vault, a limited-access folder shared with carol, holding key.
 */
function seedOrg(): Org {
  const d = new FakeDrive();
  for (const n of NAMES.slice(1)) d.addUser(n);
  const g: Record<string, string> = {};
  g.eng = d.addGroup({
    local: "eng",
    members: [emailOf("alice"), emailOf("bob")],
  });
  g.staff = d.addGroup({ local: "staff", members: [g.eng, emailOf("carol")] });
  const i: Record<string, string> = {};
  i.projects = d.addItem({
    name: "Projects",
    folder: true,
    shares: [{ type: "user", email: emailOf("alice") }],
  });
  i.plan = d.addItem({ name: "Plan", parent: i.projects });
  i.secret = d.addItem({
    name: "Secret",
    parent: i.projects,
    shares: [{ type: "user", email: emailOf("bob") }],
  });
  i.archive = d.addItem({
    name: "Archive",
    folder: true,
    parent: i.projects,
    shares: [{ type: "group", email: g.staff }],
  });
  i.old = d.addItem({ name: "Old", parent: i.archive });
  i.memo = d.addItem({
    name: "Memo",
    shares: [{ type: "domain", domain: "example.com" }],
  });
  i.link = d.addItem({ name: "Link", shares: [{ type: "anyone" }] });
  i.external = d.addItem({
    name: "External",
    shares: [{ type: "domain", domain: "other.example" }],
  });
  i.carolFolder = d.addItem({
    name: "Carol's",
    folder: true,
    owner: emailOf("carol"),
  });
  i.carolNotes = d.addItem({
    name: "Carol's notes",
    parent: i.carolFolder,
    owner: emailOf("carol"),
    shares: [{ type: "user", email: d.admin }],
  });
  i.daveDiary = d.addItem({ name: "Diary", owner: emailOf("dave") });
  i.erinDoc = d.addItem({
    name: "For erin",
    shares: [{ type: "user", email: emailOf("erin") }],
  });
  i.team = d.addSharedDrive({ name: "Team" });
  d.setDriveMember(i.team, { type: "group", email: g.eng }, true);
  i.docs = d.addItem({ name: "Docs", folder: true, parent: i.team });
  i.spec = d.addItem({ name: "Spec", parent: i.docs });
  i.top = d.addItem({ name: "Top", parent: i.team });
  i.vault = d.addItem({
    name: "Vault",
    folder: true,
    parent: i.team,
    limited: true,
    shares: [{ type: "user", email: emailOf("carol") }],
  });
  i.key = d.addItem({ name: "Key", parent: i.vault });
  return { d, i, g };
}

/** Email → member DID: everyone but erin. */
function identities(): Record<string, Did> {
  const out: Record<string, Did> = {};
  for (const n of NAMES) if (n !== "erin") out[emailOf(n)] = did(n);
  return out;
}

/** Google's APIs as pear's credential proxy gives them: a path on www.googleapis.com, token added. */
function sourceOf(d: FakeDrive, before?: (path: string) => void): SourceFetch {
  return async (path, init = {}) => {
    before?.(path);
    return d.handle(
      new Request(`https://www.googleapis.com${path}`, {
        method: init.method ?? "GET",
        headers: { ...init.headers, authorization: `Bearer ${d.token}` },
      }),
    );
  };
}

async function harness(
  o: Org,
  opts: {
    shuffle?: boolean;
    seed?: number;
    maxAttempts?: number;
    source?: SourceFetch;
    map?: boolean;
  } = {},
) {
  const h = new Harness<DriveBody>(driveConnector, {
    group: GROUP,
    shuffle: opts.shuffle,
    seed: opts.seed,
    maxAttempts: opts.maxAttempts,
    source: opts.source ?? sourceOf(o.d),
    allowedReaders: (state) => [
      ...Object.values(state.identities()),
      ...MEMBERS,
    ],
  });
  h.state.setSetting("source", { connection: "conn-1", pageSize: 2 });
  if (opts.map !== false) h.state.setIdentities(identities());
  const members = await h.pear.createClosedSpace("org.atgrp.members", "self");
  await h.pear.putRecords(
    members,
    MEMBERS.map((m) => ({
      collection: "org.atgrp.membership",
      rkey: m,
      value: { role: "member" },
    })),
  );
  // Pear's metadata space: every member reads it.
  const metadata = await h.pear.createClosedSpace(METADATA_SPACE_TYPE, "self");
  await h.pear.setMembers(metadata, MEMBERS);
  h.pear.calls.length = 0;
  return h;
}

function enqueueAll(h: Harness<DriveBody>, work: Work[]) {
  for (const w of work) h.enqueue(w.lane, w.body);
}

const space = (type: string, id: string) => `at:space/${GROUP}/${type}/${id}`;
const sorted = <T extends string>(xs: Iterable<T>): T[] => [...xs].sort();

/** Who should read: members Drive lets read, as far as the mapping or a share with everyone shows it. */
function expectedReaders(
  h: Harness<DriveBody>,
  canRead: (email: string) => boolean,
  everyone: boolean,
): Did[] {
  const mapping = h.state.identities();
  return sorted(
    NAMES.filter(
      (n) =>
        canRead(emailOf(n)) && (everyone || mapping[emailOf(n)] !== undefined),
    ).map(did),
  );
}

function sharedWithEveryone(o: Org, id: string): boolean {
  const item = o.d.items.get(id)!;
  return [...o.d.effectiveShares(item).values()].some(
    ({ grantee: g }) =>
      g.type === "anyone" || (g.type === "domain" && g.domain === o.d.domain),
  );
}

/** The spaces holding each file's record. */
function fileHomes(h: Harness<DriveBody>): Map<string, string[]> {
  const out = new Map<string, string[]>();
  for (const [uri, s] of h.pear.spaces) {
    for (const r of s.records.values()) {
      if (r.collection === FILE_COLLECTION)
        out.set(r.rkey, [...(out.get(r.rkey) ?? []), uri]);
    }
  }
  return out;
}

/** Asserts pear mirrors what the admin sees in Drive, readers included, and the run was clean. */
function expectMirror(h: Harness<DriveBody>, o: Org) {
  expect(h.violations).toEqual([]);
  expect(h.deadLetters).toEqual([]);
  expect(h.pending()).toBe(0);
  const { d } = o;
  const drives = d.listedDrives();
  expect(h.pear.spaceKeys(DRIVE_SPACE_TYPE)).toEqual(
    sorted(drives.map((x) => x.id)),
  );
  for (const drive of drives) {
    const uri = space(DRIVE_SPACE_TYPE, drive.id);
    expect(h.pear.records(uri, DRIVE_COLLECTION).get("self")).toMatchObject({
      name: drive.name,
    });
    expect(h.pear.effectiveReaders(uri), drive.name).toEqual(
      expectedReaders(h, (e) => d.canReadDrive(drive.id, e), false),
    );
  }
  const listed = d.listed();
  const folders = listed.filter((x) => x.folder);
  expect(h.pear.spaceKeys(FOLDER_SPACE_TYPE)).toEqual(
    sorted(folders.map((x) => x.id)),
  );
  for (const f of folders) {
    const uri = space(FOLDER_SPACE_TYPE, f.id);
    expect(h.pear.records(uri, FOLDER_COLLECTION).get("self")).toMatchObject({
      name: f.name,
    });
    expect(h.pear.effectiveReaders(uri), f.name).toEqual(
      expectedReaders(
        h,
        (e) => d.canRead(f.id, e),
        sharedWithEveryone(o, f.id),
      ),
    );
  }
  const files = listed.filter((x) => !x.folder);
  const homes = fileHomes(h);
  expect(sorted(homes.keys())).toEqual(sorted(files.map((x) => x.id)));
  for (const f of files) {
    const at = homes.get(f.id)!;
    expect(at, f.name).toHaveLength(1);
    expect(h.pear.records(at[0]!, FILE_COLLECTION).get(f.id)).toMatchObject({
      name: f.name,
    });
    expect(h.pear.effectiveReaders(at[0]!), f.name).toEqual(
      expectedReaders(
        h,
        (e) => d.canRead(f.id, e),
        sharedWithEveryone(o, f.id),
      ),
    );
  }
  // A file space only for a file that lives in it.
  for (const key of h.pear.spaceKeys(FILE_SPACE_TYPE)) {
    expect(homes.get(key)).toEqual([space(FILE_SPACE_TYPE, key)]);
  }
  // Each group's space is read by its mapped users, nested groups' included.
  const mapping = h.state.identities();
  for (const s of h.pear.spaces.values()) {
    if (s.type !== GROUP_SPACE_TYPE) continue;
    const email = h.pear
      .records(space(GROUP_SPACE_TYPE, s.skey), GROUP_COLLECTION)
      .get("self")!.email as string;
    const readers = [...d.groupUsers(email)].flatMap((e) => mapping[e] ?? []);
    expect(h.pear.readers(space(GROUP_SPACE_TYPE, s.skey)), email).toEqual(
      sorted(readers),
    );
  }
}

const homeOf = (h: Harness<DriveBody>, id: string) => fileHomes(h).get(id)?.[0];

describe("drive connector: sync", () => {
  it("mirrors shared drives, folders and files, each file with its folder unless shared differently", async () => {
    const o = seedOrg();
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, o);
    const { i, g } = o;
    expect(homeOf(h, i.plan!)).toBe(space(FOLDER_SPACE_TYPE, i.projects!));
    expect(homeOf(h, i.secret!)).toBe(space(FILE_SPACE_TYPE, i.secret!));
    expect(homeOf(h, i.old!)).toBe(space(FOLDER_SPACE_TYPE, i.archive!));
    expect(homeOf(h, i.spec!)).toBe(space(FOLDER_SPACE_TYPE, i.docs!));
    expect(homeOf(h, i.top!)).toBe(space(DRIVE_SPACE_TYPE, i.team!));
    expect(homeOf(h, i.carolNotes!)).toBe(
      space(FILE_SPACE_TYPE, i.carolNotes!),
    );
    // Inheritance is a space relation to the parent; the rest of the sharing adds to it.
    const secret = h.pear.spaces.get(space(FILE_SPACE_TYPE, i.secret!))!;
    expect([...secret.relations.spaces]).toEqual([
      space(FOLDER_SPACE_TYPE, i.projects!),
    ]);
    expect([...secret.relations.users]).toEqual([did("bob")]);
    const archive = h.pear.spaces.get(space(FOLDER_SPACE_TYPE, i.archive!))!;
    const staff = h.pear
      .spaceKeys(GROUP_SPACE_TYPE)
      .map((k) => space(GROUP_SPACE_TYPE, k))
      .filter(
        (uri) =>
          h.pear.records(uri, GROUP_COLLECTION).get("self")!.email === g.staff,
      );
    expect(staff).toHaveLength(1);
    expect(sorted(archive.relations.spaces)).toEqual(
      sorted([space(FOLDER_SPACE_TYPE, i.projects!), ...staff]),
    );
    // Shared with the domain, or anyone: every member, erin too.
    expect(h.pear.effectiveReaders(space(FILE_SPACE_TYPE, i.memo!))).toEqual(
      sorted(MEMBERS),
    );
    expect(h.pear.effectiveReaders(space(FILE_SPACE_TYPE, i.link!))).toEqual(
      sorted(MEMBERS),
    );
    // Another domain's people are not members.
    expect(
      h.pear.effectiveReaders(space(FILE_SPACE_TYPE, i.external!)),
    ).toEqual([did("admin")]);
    expect(homeOf(h, i.daveDiary!)).toBeUndefined();
    // A limited-access folder inherits nothing from its shared drive.
    const vault = h.pear.spaces.get(space(FOLDER_SPACE_TYPE, i.vault!))!;
    expect([...vault.relations.spaces]).toEqual([]);
    expect(h.pear.effectiveReaders(space(FOLDER_SPACE_TYPE, i.vault!))).toEqual(
      [did("admin"), did("carol")],
    );
    expect(homeOf(h, i.key!)).toBe(space(FOLDER_SPACE_TYPE, i.vault!));
  });

  it.each(SEEDS)(
    "converges under at-least-once, out-of-order delivery (seed %i)",
    async (seed) => {
      const o = seedOrg();
      const h = await harness(o, { shuffle: true, seed });
      enqueueAll(h, [...crawlStart(), ...crawlStart()]);
      await h.drain();
      // A second sync settles what an early, out-of-order read missed.
      enqueueAll(h, crawlStart());
      await h.drain();
      expectMirror(h, o);
    },
  );

  it("retries Google's rate limits, and stops on a refused token", async () => {
    const o = seedOrg();
    o.d.fail({ count: 3, status: "ratelimit" });
    o.d.fail({ count: 1, status: 429, path: "/drive/v3/files" });
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, o);

    const refused = await harness(o, {
      source: async () =>
        new Response(
          JSON.stringify({
            error: { code: 401, message: "Invalid Credentials" },
          }),
          { status: 401 },
        ),
    });
    enqueueAll(refused, crawlStart());
    await refused.drain();
    expect(
      refused.failures.some((f) => f.error instanceof ConnectionUnavailable),
    ).toBe(true);
  });
});

describe("drive connector: changes", () => {
  async function synced(opts: { shuffle?: boolean; seed?: number } = {}) {
    const o = seedOrg();
    const h = await harness(o, opts);
    enqueueAll(h, crawlStart());
    await h.drain();
    return { o, h };
  }

  it("follows edits, sharing, moves and trash from the changes feed", async () => {
    const { o, h } = await synced();
    const { d, i } = o;
    d.rename(i.plan!, "Plan v2");
    // Shared beyond its folder: a space of its own.
    d.share(i.plan!, { type: "user", email: emailOf("carol") }, true);
    // Back to its folder's sharing: back in its folder.
    d.share(i.secret!, { type: "user", email: emailOf("bob") }, false);
    d.move(i.spec!, i.projects);
    d.trash(i.archive!);
    d.share(i.memo!, { type: "domain", domain: "example.com" }, false);
    const fresh = d.addItem({
      name: "Fresh",
      parent: i.docs,
      shares: [{ type: "user", email: emailOf("dave") }],
    });
    enqueueAll(h, pollChanges());
    await h.drain();
    expectMirror(h, o);
    expect(homeOf(h, i.plan!)).toBe(space(FILE_SPACE_TYPE, i.plan!));
    expect(homeOf(h, i.secret!)).toBe(space(FOLDER_SPACE_TYPE, i.projects!));
    expect(h.pear.spaces.has(space(FILE_SPACE_TYPE, i.secret!))).toBe(false);
    // Out of the shared drive, it is shared as its new folder is.
    expect(homeOf(h, i.spec!)).toBe(space(FOLDER_SPACE_TYPE, i.projects!));
    expect(h.pear.spaces.has(space(FOLDER_SPACE_TYPE, i.archive!))).toBe(false);
    expect(homeOf(h, i.old!)).toBeUndefined();
    expect(homeOf(h, fresh)).toBe(space(FILE_SPACE_TYPE, fresh));

    // A folder shared with someone new: its files follow.
    d.share(i.projects!, { type: "user", email: emailOf("dave") }, true);
    d.delete(i.link!);
    enqueueAll(h, pollChanges());
    await h.drain();
    expectMirror(h, o);
    expect(
      h.pear.effectiveReaders(space(FOLDER_SPACE_TYPE, i.projects!)),
    ).toContain(did("dave"));
    expect(homeOf(h, i.spec!)).toBe(space(FOLDER_SPACE_TYPE, i.projects!));
  });

  it("notes where the feed starts on the first poll, and reads nothing before it", async () => {
    const o = seedOrg();
    const seen: string[] = [];
    const h = await harness(o, { source: sourceOf(o.d, (p) => seen.push(p)) });
    enqueueAll(h, pollChanges());
    await h.drain();
    expect(seen.map((p) => p.split("?")[0])).toEqual([
      "/drive/v3/changes/startPageToken",
    ]);
    expect(h.pear.spaces.size).toBe(2);
  });

  it.each(SEEDS)(
    "gives the same mirror whatever order changes are followed in (seed %i)",
    async (seed) => {
      const { o, h } = await synced({ shuffle: true, seed });
      const { d, i } = o;
      d.share(i.top!, { type: "user", email: emailOf("carol") }, true);
      d.share(i.top!, { type: "user", email: emailOf("carol") }, false);
      d.share(i.top!, { type: "user", email: emailOf("carol") }, true);
      d.rename(i.docs!, "Docs v2");
      d.setDriveMember(i.team!, { type: "user", email: emailOf("dave") }, true);
      enqueueAll(h, [...pollChanges(), ...pollChanges()]);
      await h.drain();
      // A crawl settles what out-of-order reads of the feed missed.
      enqueueAll(h, crawlStart());
      await h.drain();
      expectMirror(h, o);
    },
  );

  it("follows group membership and removed groups at the next sync", async () => {
    const { o, h } = await synced();
    const { d, g, i } = o;
    d.setGroupMember(g.eng!, emailOf("dave"), true);
    d.setGroupMember(g.staff!, emailOf("carol"), false);
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, o);
    expect(
      h.pear.effectiveReaders(space(FOLDER_SPACE_TYPE, i.archive!)),
    ).toContain(did("dave"));

    d.share(i.archive!, { type: "group", email: g.staff! }, false);
    d.deleteGroup(g.staff!);
    enqueueAll(h, [...pollChanges(), ...crawlStart()]);
    await h.drain();
    expectMirror(h, o);
    expect(h.pear.spaceKeys(GROUP_SPACE_TYPE)).toHaveLength(1);
  });
});

describe("drive connector: identities", () => {
  async function verifiedEmails(
    h: Harness<DriveBody>,
    emails: Record<string, string>,
  ) {
    const metadata = await h.pear.createClosedSpace(
      METADATA_SPACE_TYPE,
      "self",
    );
    await h.pear.putRecords(
      metadata,
      Object.entries(emails).map(([name, email]) => ({
        collection: MEMBER_EMAIL_COLLECTION,
        rkey: did(name),
        value: { email },
      })),
    );
  }

  it("links Drive users to members by verified email, and gives them their readers", async () => {
    const o = seedOrg();
    const h = await harness(o, { map: false });
    await verifiedEmails(h, {
      alice: "Alice@example.com",
      carol: "carol@example.com",
    });
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.state.identities()).toEqual({
      [emailOf("alice")]: did("alice"),
      [emailOf("carol")]: did("carol"),
    });
    expectMirror(h, o);
    const published = h.pear.records(
      identitiesSpace(GROUP),
      IDENTITY_COLLECTION,
    );
    expect(published.get(identityRkey(emailOf("alice")))).toMatchObject({
      sourceId: emailOf("alice"),
      did: did("alice"),
    });
    expect(h.pear.readers(identitiesSpace(GROUP))).toEqual(sorted(MEMBERS));
  });

  it("applies a new mapping from what was staged, without reading Google", async () => {
    const o = seedOrg();
    const seen: string[] = [];
    let watching = false;
    const h = await harness(o, {
      source: sourceOf(o.d, (p) => watching && seen.push(p)),
    });
    enqueueAll(h, crawlStart());
    await h.drain();
    watching = true;
    enqueueAll(
      h,
      identitiesSet({ ...identities(), [emailOf("erin")]: did("erin") }),
    );
    await h.drain();
    expect(seen).toEqual([]);
    expectMirror(h, o);
    expect(
      h.pear.effectiveReaders(space(FILE_SPACE_TYPE, o.i.erinDoc!)),
    ).toEqual([did("admin"), did("erin")]);
  });

  it("suggests only unambiguous matches", () => {
    expect(
      suggestIdentities([
        { did: did("a"), email: "A@x.com" },
        { did: did("s"), email: "shared@x.com" },
        { did: did("t"), email: "shared@x.com" },
        { did: did("n") },
      ]),
    ).toEqual({ "a@x.com": did("a") });
    expect(identitiesMatch()).toEqual([
      { lane: "access", body: { t: "identities.match" } },
    ]);
  });
});

describe("a change of links that reaches many spaces", () => {
  it("restages 1,000 spaces in 10 sends", async () => {
    const h = await harness(seedOrg(), { map: false });
    for (let i = 0; i < 1_000; i++) h.state.stageReaders(`item:${1_000 + i}`, ["erin"]);
    const [set] = identitiesSet({ erin: did("erin") });
    await driveConnector.handleAccess(h.context("access"), set!.body);
    expect(h.queues.access).toHaveLength(1_000);
    expect(h.queues.access[7]!.body).toEqual({ t: "item.apply", id: "1007" });
    // And one for publishing the links.
    expect(h.sends).toBe(11);
  });
});

describe("a deletion pear refuses", () => {
  it("found by a crawl is made by the retry", async () => {
    const o = seedOrg();
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    // A shared drive with its folders and files, a file of its own space,
    // and a file in a folder that stays.
    o.d.drives.delete(o.i.team!);
    o.d.delete(o.i.memo!);
    o.d.delete(o.i.plan!);
    // Refused once each, as by a session whose role comes back.
    h.pear.refuseOnce("deleteRecords", "deleteSpace");
    enqueueAll(h, crawlStart());
    await h.drain();
    const failed = h.failures.map((f) => f.body as DriveBody);
    // The file, which the changes feed found too.
    expect(failed).toContainEqual({ t: "item", id: o.i.memo });
    expect(failed).toContainEqual(
      expect.objectContaining({ t: "crawl.gone", kind: "drive" }),
    );
    for (const f of h.failures) expect(f.error).toMatchObject({ status: 403, error: "NotAuthorized" });
    expectMirror(h, o);
  });

  it("again and again holds up neither the other items nor the next stage, and repeats no other work", async () => {
    const o = seedOrg();
    const h = await harness(o, { maxAttempts: 11 });
    enqueueAll(h, crawlStart());
    await h.drain();
    // The shared drive goes, and Projects with all in it; the drive's space
    // and Projects' own cannot be deleted.
    o.d.drives.delete(o.i.team!);
    o.d.delete(o.i.projects!);
    const stuck = [
      space(DRIVE_SPACE_TYPE, o.i.team!),
      space(FOLDER_SPACE_TYPE, o.i.projects!),
    ];
    h.pear.refused = (c) =>
      c.method === "deleteSpace" && stuck.includes(c.space!);
    h.sent.length = 0;
    h.enqueue("content", { t: "crawl.drives" });
    await h.drain();
    expect(h.failures).toHaveLength(22);
    expect(h.deadLetters.map((m) => m.body)).toEqual([
      expect.objectContaining({ t: "crawl.gone", kind: "drive" }),
      expect.objectContaining({ t: "crawl.gone", kind: "folder" }),
    ]);
    expect(h.repeats()).toEqual([]);
    const sent = h.sent.map((m) => m.body);
    expect(sent).toContainEqual({ t: "crawl.files", kind: "folder" });
    expect(sent).toContainEqual({ t: "crawl.files", kind: "file" });
    const folders = h.pear.spaceKeys(FOLDER_SPACE_TYPE);
    expect(folders).toContain(o.i.projects!);
    expect(folders).not.toContain(o.i.archive!);
    expect(h.pear.spaceKeys(FILE_SPACE_TYPE)).not.toContain(o.i.secret!);
    // Still owed: the next crawl deletes them.
    h.deadLetters.length = 0;
    h.pear.refused = false;
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, o);
  });

  it("a folder that came back since the crawl began is not deleted", async () => {
    const o = seedOrg();
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    const [first, second] = [o.i.docs!, o.i.vault!].sort();
    o.d.delete(first!);
    o.d.delete(second!);
    h.pear.refused = ({ method, space: s }) => {
      if (method === "deleteSpace" && s === space(FOLDER_SPACE_TYPE, first!))
        h.state.remember("folders", second!);
      return false;
    };
    await driveConnector.handleContent(h.context("content"), {
      t: "crawl.files",
      kind: "folder",
    });
    for (let i = 0; i < 50 && h.queues.content.length; i++) await h.drain(1);
    expect(h.pear.spaces.has(space(FOLDER_SPACE_TYPE, first!))).toBe(false);
    expect(h.pear.spaces.has(space(FOLDER_SPACE_TYPE, second!))).toBe(true);
  });

  it("a file whose folder is gone is not placed in it while its removal waits", async () => {
    const o = seedOrg();
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    const { plan, projects } = o.i;
    expect(homeOf(h, plan!)).toBe(space(FOLDER_SPACE_TYPE, projects!));
    // The folder is no longer listed, but a file in it still is.
    const listed = o.d.listed.bind(o.d);
    o.d.listed = () => listed().filter((i) => i.id !== projects);
    h.pear.refused = (c) => c.method === "deleteSpace";
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(homeOf(h, plan!)).toBe(space(FILE_SPACE_TYPE, plan!));
    h.pear.refused = false;
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.pear.spaces.has(space(FOLDER_SPACE_TYPE, projects!))).toBe(false);
    expect(homeOf(h, plan!)).toBe(space(FILE_SPACE_TYPE, plan!));
  });
});

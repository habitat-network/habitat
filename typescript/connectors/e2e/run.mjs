// End-to-end check of the reference connector against a real pear.
//
// Expects pear and its TLS front already running for habitat-e2e.dev (see
// testbed.sh). Starts the fake source and the connector (wrangler dev), then
// as admin.test (pear's passthrough login) creates a group through the
// connector, configures the source, syncs, and checks that what is in the
// source shows up in pear: channel spaces, their readers and their message
// records. Then changes the source and checks pear follows.
//
//   source <scratch>/tb/env.sh && node typescript/connectors/e2e/run.mjs
import { spawn } from "node:child_process";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const require = createRequire(import.meta.url);
const { chromium } = require("playwright");

const here = path.dirname(fileURLToPath(import.meta.url));
const repo = path.resolve(here, "../../..");
const SOURCE_PORT = Number(process.env.SOURCE_PORT ?? 4000);
const CONNECTOR_PORT = Number(process.env.CONNECTOR_PORT ?? 8787);
const SOURCE = `http://127.0.0.1:${SOURCE_PORT}`;
const CONNECTOR = `http://127.0.0.1:${CONNECTOR_PORT}`;
const PEAR = process.env.PEAR_URL ?? "https://habitat-e2e.dev";
const ADMIN_TOKEN = "dev-admin-token";
const ADMIN_HANDLE = "admin.test";
const ADMIN_DID = "did:web:admin.test";
// Not group members: whether pear accepts them as readers is itself checked.
const BOB_DID = "did:web:bob.test";

const children = [];
function start(name, cmd, args, opts) {
  // Each child leads its own process group, so stopping it also stops what it
  // started (pnpm -> wrangler -> workerd).
  const child = spawn(cmd, args, { stdio: ["ignore", "pipe", "pipe"], detached: true, ...opts });
  const log = [];
  const keep = (b) => {
    log.push(b.toString());
    if (process.env.E2E_VERBOSE) process.stderr.write(`[${name}] ${b}`);
  };
  child.stdout.on("data", keep);
  child.stderr.on("data", keep);
  children.push({ name, child, log });
  return child;
}
function stopAll() {
  for (const { child } of children) {
    try {
      process.kill(-child.pid, "SIGKILL");
    } catch {
      // already gone
    }
  }
}
function dumpLogs(names) {
  for (const { name, log } of children)
    if (!names || names.includes(name))
      process.stderr.write(`\n----- ${name} -----\n${log.join("").slice(-8000)}\n`);
}

async function waitFor(what, fn, { timeoutMs = 60_000, intervalMs = 500 } = {}) {
  const deadline = Date.now() + timeoutMs;
  let last;
  while (Date.now() < deadline) {
    try {
      const v = await fn();
      if (v) return v;
    } catch (err) {
      last = err;
    }
    await new Promise((r) => setTimeout(r, intervalMs));
  }
  throw new Error(`timed out waiting for ${what}${last ? `: ${last.message}` : ""}`);
}

async function json(method, url, body, headers = {}) {
  const res = await fetch(url, {
    method,
    headers: { "content-type": "application/json", ...headers },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  if (!res.ok) throw new Error(`${method} ${url} -> ${res.status}: ${text}`);
  return text ? JSON.parse(text) : undefined;
}
const admin = { authorization: `Bearer ${ADMIN_TOKEN}` };

const results = [];
async function step(name, fn) {
  const t = Date.now();
  try {
    await fn();
    results.push({ name, ok: true, ms: Date.now() - t });
    console.log(`PASS ${name} (${Date.now() - t} ms)`);
  } catch (err) {
    results.push({ name, ok: false, error: err.message });
    console.log(`FAIL ${name}: ${err.message}`);
    throw err;
  }
}

async function records(group) {
  return json("GET", `${CONNECTOR}/admin/groups/${encodeURIComponent(group)}/records`, undefined, admin);
}
function spaceFor(snapshot, channelId) {
  return snapshot.spaces.find((s) => s.uri.endsWith(`/${channelId}`));
}
function texts(space) {
  return (space?.records ?? []).map((r) => r.value.text).sort();
}
function readers(space, group) {
  return (space?.members ?? []).filter((d) => d !== group).sort();
}
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

async function main() {
  start("fake-source", "node", ["--experimental-strip-types", "src/main.ts"], {
    cwd: path.join(repo, "typescript/connectors/fake-source"),
    env: { ...process.env, PORT: String(SOURCE_PORT) },
  });
  start(
    "connector",
    "pnpm",
    [
      "exec", "wrangler", "dev", "--ip", "127.0.0.1", "--port", String(CONNECTOR_PORT),
      "--var", `PEAR_URL:${PEAR}`, "--var", `CONNECTOR_BASE_URL:${CONNECTOR}`,
      "--var", `CONNECTOR_ADMIN_TOKEN:${ADMIN_TOKEN}`, "--test-scheduled",
    ],
    { cwd: path.join(repo, "typescript/connectors/reference"), env: { ...process.env, CI: "1" } },
  );
  await waitFor("fake source", async () => (await fetch(`${SOURCE}/admin/health`).catch(() => null)) !== null);
  await waitFor("connector", async () => (await fetch(`${CONNECTOR}/`).catch(() => null)) !== null, { timeoutMs: 90_000 });

  // The source: admin and bob; #general (public, both), #secret (private, bob).
  const ws = await json("POST", `${SOURCE}/admin/workspaces`, {});
  const W = `${SOURCE}/admin/${ws.workspaceId}`;
  const adminUser = await json("POST", `${W}/users`, { email: "admin@example.com", name: "Admin" });
  const bob = await json("POST", `${W}/users`, { email: "bob@example.com", name: "Bob" });
  await json("POST", `${W}/users`, { email: "unlinked@example.com", name: "Unlinked" });
  const general = await json("POST", `${W}/channels`, { name: "general", private: false, members: [adminUser.id, bob.id] });
  const secret = await json("POST", `${W}/channels`, { name: "secret", private: true, members: [bob.id] });
  await json("POST", `${W}/messages`, { channelId: general.id, authorId: adminUser.id, text: "hello general" });
  const m2 = await json("POST", `${W}/messages`, { channelId: general.id, authorId: bob.id, text: "second" });
  await json("POST", `${W}/messages`, { channelId: secret.id, authorId: bob.id, text: "top secret" });

  let group;
  await step("admin creates a group and connects the connector through pear", async () => {
    const browser = await chromium.launch();
    try {
      const page = await (await browser.newContext({ ignoreHTTPSErrors: true })).newPage();
      const callback = page.waitForResponse((r) => r.url().startsWith(`${CONNECTOR}/oauth/callback`), { timeout: 60_000 });
      await page.goto(`${CONNECTOR}/connect?create=1&admin=${ADMIN_HANDLE}`);
      await page.getByLabel("Group name").fill("Connector E2E");
      await page.getByLabel("Group handle").fill(`c${Date.now().toString(36)}`);
      const creator = page.getByLabel("Your handle");
      if (await creator.isEditable()) await creator.fill(ADMIN_HANDLE);
      await page.getByRole("button", { name: "Create group" }).click();
      const authorize = page.getByRole("button", { name: "Authorize" });
      await authorize.waitFor({ timeout: 30_000 });
      await authorize.click();
      const res = await callback;
      const body = await res.json().catch(async () => ({ error: await res.text() }));
      if (!body.group) throw new Error(`callback said ${JSON.stringify(body)}`);
      group = body.group;
      console.log(`  group ${group}`);
    } finally {
      await browser.close();
    }
  });

  await step("admin configures the source and identities", async () => {
    const g = encodeURIComponent(group);
    await json("PUT", `${CONNECTOR}/admin/groups/${g}/settings`, {
      source: { baseUrl: SOURCE, token: ws.token, webhookSecret: "e2e-webhook-secret" },
      identities: { "admin@example.com": ADMIN_DID, "bob@example.com": BOB_DID },
    }, admin);
    await json("PUT", `${W}/webhook`, { url: `${CONNECTOR}/webhook/${g}`, secret: "e2e-webhook-secret" });
  });

  await step("a full sync mirrors channels, readers and messages into pear", async () => {
    await json("POST", `${CONNECTOR}/admin/groups/${encodeURIComponent(group)}/sync`, {}, admin);
    await waitFor("mirrored state", async () => {
      const s = await records(group);
      const g = spaceFor(s, general.id), x = spaceFor(s, secret.id);
      return (
        same(texts(g), ["hello general", "second"]) &&
        same(texts(x), ["top secret"]) &&
        same(readers(g, group), [ADMIN_DID, BOB_DID].sort()) &&
        same(readers(x, group), [BOB_DID])
      );
    });
  });

  await step("a new message in the source appears as a record", async () => {
    await json("POST", `${W}/messages`, { channelId: general.id, authorId: bob.id, text: "third" });
    await waitFor("new record", async () => texts(spaceFor(await records(group), general.id)).includes("third"));
  });

  await step("an edited message updates its record", async () => {
    await json("PATCH", `${W}/messages/${m2.id}`, { text: "second (edited)" });
    await waitFor("edited record", async () =>
      texts(spaceFor(await records(group), general.id)).includes("second (edited)"));
  });

  await step("a deleted message removes its record", async () => {
    await json("DELETE", `${W}/messages/${m2.id}`);
    await waitFor("deleted record", async () =>
      !texts(spaceFor(await records(group), general.id)).some((t) => t.startsWith("second")));
  });

  await step("adding admin to the private channel makes them a reader", async () => {
    await json("PUT", `${W}/channels/${secret.id}/members`, { members: [bob.id, adminUser.id] });
    await waitFor("admin reads #secret", async () =>
      same(readers(spaceFor(await records(group), secret.id), group), [ADMIN_DID, BOB_DID].sort()));
  });

  await step("making #general private without bob removes bob as a reader", async () => {
    await json("PUT", `${W}/channels/${general.id}/members`, { members: [adminUser.id] });
    await json("PATCH", `${W}/channels/${general.id}`, { private: true });
    await waitFor("bob removed from #general", async () =>
      same(readers(spaceFor(await records(group), general.id), group), [ADMIN_DID]));
  });

  await step("deleting a channel deletes its space", async () => {
    await json("DELETE", `${W}/channels/${secret.id}`);
    await waitFor("space gone", async () => !spaceFor(await records(group), secret.id));
  });

  await step("a group that never connected is refused before its object is touched", async () => {
    const stranger = encodeURIComponent("did:web:stranger.habitat-e2e.dev");
    const hook = await fetch(`${CONNECTOR}/webhook/${stranger}`, { method: "POST", body: "{}" });
    if (hook.status !== 404) throw new Error(`webhook: expected 404, got ${hook.status}`);
    const settings = await fetch(`${CONNECTOR}/admin/groups/${stranger}/settings`, {
      method: "PUT",
      headers: { authorization: `Bearer ${ADMIN_TOKEN}`, "content-type": "application/json" },
      body: "{}",
    });
    if (settings.status !== 404) throw new Error(`settings: expected 404, got ${settings.status}`);
  });
}

main()
  .then(() => {
    console.log(`\n${results.filter((r) => r.ok).length}/${results.length} steps passed`);
  })
  .catch((err) => {
    console.error(`\nE2E failed: ${err.stack ?? err}`);
    dumpLogs(process.env.E2E_LOGS?.split(",") ?? ["connector"]);
    process.exitCode = 1;
  })
  .finally(() => {
    stopAll();
    process.exit();
  });

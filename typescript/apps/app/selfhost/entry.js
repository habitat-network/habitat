// The self-hosted image's entry: the built app (./index.js, from
// src/server/entry.ts), plus the two things Cloudflare does for the deployed
// one. build.mjs copies this file next to the build.
//
//  - Settings: wrangler refuses to deploy without them; here they are
//    environment variables, and an unset one would surface as an odd error
//    deep in a request.
//  - D1 migrations: `wrangler d1 migrations apply` can't reach a self-hosted
//    database, so they are applied before the first request is answered.
import app from "./index.js";
import migrations from "./migrations.json";

export * from "./index.js";

const REQUIRED = [
  "APP_BASE_URL",
  "APP_HABITAT_URL",
  "APP_RUN_DOMAIN",
  "APP_SESSION_SECRET",
  "APP_CREDENTIALS_KEY",
];

// The same table wrangler keeps, so either can tell what has been applied.
const TABLE = `CREATE TABLE IF NOT EXISTS d1_migrations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT UNIQUE,
  applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL
)`;

async function migrate(db) {
  await db.prepare(TABLE).run();
  const { results } = await db.prepare("SELECT name FROM d1_migrations").all();
  const applied = new Set(results.map((row) => row.name));
  for (const { name, statements } of migrations) {
    if (applied.has(name)) continue;
    // One batch is one transaction: a migration applies whole or not at all.
    await db.batch([
      ...statements.map((sql) => db.prepare(sql)),
      db.prepare("INSERT INTO d1_migrations (name) VALUES (?)").bind(name),
    ]);
    console.log(`applied migration ${name}`);
  }
}

async function start(env) {
  const missing = REQUIRED.filter((name) => !env[name]);
  if (missing.length > 0) throw new Error(`set ${missing.join(", ")}`);
  for (const name of ["APP_BASE_URL", "APP_HABITAT_URL"]) {
    // "https://" is what docker-compose.yml passes for a domain left unset.
    if (!URL.canParse(env[name])) {
      throw new Error(`${name} isn't a URL: ${env[name]}`);
    }
  }
  await migrate(env.DB);
}

let started;

export default {
  async fetch(request, env, ctx) {
    try {
      await (started ??= start(env));
    } catch (err) {
      started = undefined; // try again on the next request
      console.error("the app can't start:", err);
      return new Response("The app can't start. See its logs.\n", {
        status: 503,
      });
    }
    // For health checks: answers once the database is migrated.
    if (new URL(request.url).pathname === "/health") return new Response("ok");
    return app.fetch(request, env, ctx);
  },
};

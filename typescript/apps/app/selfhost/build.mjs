// Turns the app's production build (dist/) into a directory plain workerd can
// serve, for the self-hosted image (see Dockerfile):
//
//   node selfhost/build.mjs <out>
//
//   <out>/config.capnp   workerd's config, generated below
//   <out>/server/        the Worker's modules, entry.js and migrations.json
//   <out>/client/        static assets
//
// workerd can read a wrangler.json itself, but that has no way to bind the
// loader Apps run on, or to allow requests to private addresses. So this
// writes workerd's own format, from the wrangler.json the build emits. A kind
// of binding it doesn't know fails the build rather than going missing.
import {
  cpSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const out = path.resolve(process.argv[2] ?? path.join(root, "dist/selfhost"));
const wrangler = JSON.parse(
  readFileSync(path.join(root, "dist/server/wrangler.json"), "utf8"),
);

// Names the directory each class's objects are stored in. NEVER change one:
// workerd would start with empty storage. When a class is renamed, keep its
// value under the new name.
const STORAGE_KEYS = {
  DocRoom: "app-DocRoom",
  UserHost: "app-UserHost",
  GroupHost: "app-GroupHost",
};
// The same, for D1.
const D1_STORAGE_KEY = "app-D1";

const SECRETS = ["APP_SESSION_SECRET", "APP_CREDENTIALS_KEY"];

// Fields of the built wrangler.json that hold bindings this handles, or that
// only matter to a deploy on Cloudflare.
const KNOWN = new Set([
  "$schema",
  "assets",
  "compatibility_date",
  "compatibility_flags",
  "configPath",
  "d1_databases",
  "definedEnvironments",
  "dev",
  "durable_objects",
  "jsx_factory",
  "jsx_fragment",
  "main",
  "migrations",
  "name",
  "no_bundle",
  "observability",
  "previews",
  "python_modules",
  "rules",
  "topLevelName",
  "upload_source_maps",
  "userConfigPath",
  "vars",
  "worker_loaders",
]);

if (wrangler.main !== "index.js") {
  // selfhost/entry.js imports it by name.
  throw new Error(`the build's main module is ${wrangler.main}, not index.js`);
}

function isEmpty(value) {
  if (value === null || typeof value !== "object") return false;
  return Object.values(value).every(isEmpty);
}

for (const [field, value] of Object.entries(wrangler)) {
  if (!KNOWN.has(field) && !isEmpty(value)) {
    throw new Error(
      `wrangler.jsonc sets ${field}, which selfhost/build.mjs doesn't support`,
    );
  }
}

// Cap'n Proto text literals escape like JSON for the characters used here.
const text = (value) => JSON.stringify(value);

function moduleField(file) {
  if (/\.m?js$/.test(file)) return "esModule";
  if (file.endsWith(".json")) return "json";
  if (file.endsWith(".wasm")) return "wasm";
  if (/\.(txt|html|css|sql)$/.test(file)) return "text";
  throw new Error(`no workerd module type for ${file}`);
}

rmSync(out, { recursive: true, force: true });
mkdirSync(out, { recursive: true });
const skipped = (file) => file.endsWith(".map") || /wrangler\.json$/.test(file);
cpSync(path.join(root, "dist/server"), path.join(out, "server"), {
  recursive: true,
  filter: (file) => !skipped(file) && !/\/\.[^/]*$/.test(file),
});
cpSync(path.join(root, "dist/client"), path.join(out, "client"), {
  recursive: true,
});
cpSync(path.join(root, "selfhost/entry.js"), path.join(out, "server/entry.js"));

const migrations = readdirSync(path.join(root, "drizzle"))
  .filter((file) => file.endsWith(".sql"))
  .sort()
  .map((name) => ({
    name,
    statements: readFileSync(path.join(root, "drizzle", name), "utf8")
      .split("--> statement-breakpoint")
      .map((sql) => sql.trim())
      .filter(Boolean),
  }));
writeFileSync(
  path.join(out, "server/migrations.json"),
  JSON.stringify(migrations),
);

// The entry module comes first: workerd runs the first in the list.
const files = readdirSync(path.join(out, "server"), {
  recursive: true,
  withFileTypes: true,
})
  .filter((entry) => entry.isFile())
  .map((entry) =>
    path.relative(
      path.join(out, "server"),
      path.join(entry.parentPath, entry.name),
    ),
  )
  .sort((a, b) => (b === "entry.js") - (a === "entry.js") || (a < b ? -1 : 1));
const modules = files.map(
  (file) =>
    `(name = ${text(file)}, ${moduleField(file)} = embed ${text(`server/${file}`)})`,
);

const objects = wrangler.durable_objects.bindings;
const bindings = [
  ...[...Object.keys(wrangler.vars), ...SECRETS].map(
    (name) => `(name = ${text(name)}, fromEnvironment = ${text(name)})`,
  ),
  ...objects.map(
    (o) =>
      `(name = ${text(o.name)}, durableObjectNamespace = (className = ${text(o.class_name)}))`,
  ),
  // workerd's own D1 client and server, as it sets them up for a wrangler.json.
  ...wrangler.d1_databases.map(
    (db) => `(name = ${text(db.binding)}, wrapped = (
        moduleName = "cloudflare-internal:d1-api",
        innerBindings = [(
          name = "fetcher",
          service = (name = "d1", props = (json = ${text(JSON.stringify({ database: db.database_name }))}))
        )]
      ))`,
  ),
  ...wrangler.worker_loaders.map(
    (l) =>
      `(name = ${text(l.binding)}, workerLoader = (limits = (memoryMb = 128)))`,
  ),
];

const namespaces = objects.map((o) => {
  const key = STORAGE_KEYS[o.class_name];
  if (!key) throw new Error(`add ${o.class_name} to STORAGE_KEYS`);
  return `(className = ${text(o.class_name)}, uniqueKey = ${text(key)}, enableSql = true)`;
});

const list = (items, indent) =>
  `[\n${items.map((item) => `${indent}  ${item},`).join("\n")}\n${indent}]`;

writeFileSync(
  path.join(out, "config.capnp"),
  `# Generated by typescript/apps/app/selfhost/build.mjs.
using Workerd = import "/workerd/workerd.capnp";

# What the app may reach over the network. Pick one on workerd's command line:
#
#   public   public addresses only, workerd's default. HTTP_PROXY, HTTPS_PROXY
#            and NO_PROXY apply.
#   private  private addresses too, for a pear or PDS whose name resolves to
#            one. Members' identities name the hosts the app calls, so this
#            lets them point it at other services on your network.
const public :Workerd.Config = (services = .services, sockets = .sockets);
const private :Workerd.Config = (
  services = .servicesWithPrivateNetwork,
  sockets = .sockets,
);

const sockets :List(Workerd.Socket) = [
  (name = "http", address = "0.0.0.0:8080", http = (), service = "assets"),
];

const services :List(Workerd.Service) = [
  .appService, .assetsService, .d1Service, .stateService,
];
const servicesWithPrivateNetwork :List(Workerd.Service) = [
  .internetService, .appService, .assetsService, .d1Service, .stateService,
];

const internetService :Workerd.Service = (
  name = "internet",
  network = (allow = ["public", "private"], tlsOptions = (trustBrowserCas = true)),
);

# Everything the app stores: a directory per Durable Object class, and D1's.
const stateService :Workerd.Service = (
  name = "state",
  disk = (path = "/data", writable = true),
);

# Answers with a static file, or else asks the app.
const assetsService :Workerd.Service = (
  name = "assets",
  assets = (path = "/app/client", userWorker = "app"),
);

const d1Service :Workerd.Service = (
  name = "d1",
  worker = (
    modules = [(name = "d1.js", bundled = "/workerd/d1.js")],
    compatibilityDate = "2026-01-01",
    bindings = [
      (name = "DATABASE", durableObjectNamespace = (className = "D1Database")),
    ],
    durableObjectNamespaces = [
      (className = "D1Database", uniqueKey = ${text(D1_STORAGE_KEY)}, enableSql = true),
    ],
    durableObjectStorage = (localDisk = "state"),
  ),
);

const appService :Workerd.Service = (
  name = "app",
  worker = (
    compatibilityDate = ${text(wrangler.compatibility_date)},
    compatibilityFlags = ${JSON.stringify(wrangler.compatibility_flags)},
    bindings = ${list(bindings, "    ")},
    durableObjectNamespaces = ${list(namespaces, "    ")},
    durableObjectStorage = (localDisk = "state"),
    modules = ${list(modules, "    ")},
  ),
);
`,
);
console.log(`wrote ${out}`);

import { CloudflareTracer } from "@effect/platform-cloudflare";
import { tracing } from "cloudflare:workers";
import { Effect, Layer, Logger, ManagedRuntime } from "effect";
import { GroupAccess } from "@/server/group/access";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { GroupHosts } from "@/server/hosts/groupHosts";
import { AtgrpHosts } from "@/server/xrpc/atgrpHosts";
import { Xrpc } from "@/server/xrpc/client";
import { AppEnv, Database, OAuth } from "./services";

// How the app's services are wired. Two lifetimes:
//
// - IsolateLayer is built once per isolate (runEffect's runtime, ./run.ts):
//   the services that hold no in-flight state, so sharing them across
//   requests is safe.
// - RequestLayer is built afresh for every run (provideRequestServices): the
//   services that hold a request's own state.
//
// OAuth must never be shared across requests: its client dedupes concurrent
// session restores per DID through a map of pending promises
// (CachedGetter). A Worker never settles a promise once the request that
// created it ends, so a restore cut short by a disconnect stays pending in
// that map forever, and every later restore of that DID in the isolate spins
// on it, burning CPU and allocating until the isolate runs out of memory.
// (Calls as a session don't have the problem: the client of its UserHost or
// GroupHost lives in a Durable Object, which keeps running after the request
// that started a restore has gone.) SpaceCredentials caches the space
// credentials minted with the request's sessions, for the request, and
// GroupAccess the groups' rosters and roles read for it. AtgrpHosts
// resolves groups' hosts with the request's OAuth client.

// AppLayer is the services that hold no in-flight state, over an AppEnv:
// Xrpc reaches the session hosts, and holds nothing per request.
const AppLayer = Layer.mergeAll(Database.layer, GroupHosts.layer, Xrpc.layer);

export const IsolateLayer = AppLayer.pipe(Layer.provideMerge(AppEnv.layer));

export const RequestLayer = GroupAccess.layer.pipe(
  Layer.provideMerge(SpaceCredentials.layer),
  Layer.provideMerge(AtgrpHosts.layer),
  Layer.provideMerge(OAuth.layer),
);

export type RequestServices = Layer.Success<typeof RequestLayer>;

// provideRequestServices gives effect the request-scoped services, built for
// this run alone. Layer.fresh makes that explicit: in Effect v4 a layer
// already built by an enclosing runtime or provide would otherwise be
// reused, so RequestLayer must never be built anywhere longer-lived.
export const provideRequestServices = <A, E, R>(
  effect: Effect.Effect<A, E, R>,
) => effect.pipe(Effect.provide(Layer.fresh(RequestLayer)));

// ObservabilityLayer is where every runtime's logs and spans go: one JSON
// object per log line in production, which Workers Logs indexes field by
// field, and Effect spans as Cloudflare trace spans.
export const ObservabilityLayer = Layer.mergeAll(
  Logger.layer([
    import.meta.env.DEV ? Logger.consolePretty() : Logger.consoleJson,
  ]),
  // Effect spans join the Workers trace (observability.traces in
  // wrangler.jsonc). Local runtimes (the test pool, `vite dev`) can ship a
  // stub `tracing` without withActiveSpan, which the tracer needs, so they
  // run without it.
  typeof tracing.withActiveSpan === "function"
    ? CloudflareTracer.layer
    : Layer.empty,
);

// objectRuntime runs Effects for code outside a request, which runEffect
// doesn't reach: a Durable Object builds one for its lifetime. Like a
// request's run, each run gets the request services afresh, so nothing
// session-scoped outlives it, and logs and spans as a request's do. A run
// rejects with the typed failure itself (SessionExpired, HabitatError).
export function objectRuntime(env: Env) {
  const runtime = ManagedRuntime.make(
    Layer.mergeAll(AppLayer, ObservabilityLayer).pipe(
      Layer.provideMerge(Layer.succeed(AppEnv, env)),
    ),
  );
  type Services = ManagedRuntime.ManagedRuntime.Services<typeof runtime>;
  const run = <A, E>(
    name: string,
    effect: Effect.Effect<A, E, Services | RequestServices>,
  ): Promise<A> =>
    runtime.runPromise(
      effect.pipe(Effect.withSpan(name), provideRequestServices),
    );
  // fork starts a long-lived Effect (a group's stream) on the object's
  // runtime. It gets no request services: nothing session-scoped may live
  // as long as it does.
  const fork = <A, E>(name: string, effect: Effect.Effect<A, E, Services>) =>
    runtime.runFork(effect.pipe(Effect.withSpan(name)));
  return Object.assign(run, { fork });
}

export type ObjectRuntime = ReturnType<typeof objectRuntime>;

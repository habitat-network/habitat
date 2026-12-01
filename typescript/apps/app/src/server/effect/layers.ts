import { Effect, Layer } from "effect";
import { GroupSnapshots } from "@/server/groupSnapshot";
import { SpaceReads } from "@/server/spaceReads";
import { OrgStreams } from "@/server/stream";
import { AppEnv, Database, Habitat, OAuth } from "./services";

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
// (Calls as a session don't have the problem: their SessionHost's client
// lives in a Durable Object, which keeps running after the request that
// started a restore has gone.) SpaceReads caches resolved identities and
// space credentials, minted with the request's sessions, for the request,
// and GroupSnapshots the groups' rosters and roles read through it.

export const IsolateLayer = Layer.mergeAll(
  Database.layer,
  OrgStreams.layer,
).pipe(Layer.provideMerge(AppEnv.layer));

export const RequestLayer = GroupSnapshots.layer.pipe(
  Layer.provideMerge(SpaceReads.layer),
  Layer.provideMerge(Layer.mergeAll(Habitat.layer, OAuth.layer)),
);

export type RequestServices = Layer.Success<typeof RequestLayer>;

// provideRequestServices gives effect the request-scoped services, built for
// this run alone. Layer.fresh makes that explicit: in Effect v4 a layer
// already built by an enclosing runtime or provide would otherwise be
// reused, so RequestLayer must never be built anywhere longer-lived.
export const provideRequestServices = <A, E, R>(
  effect: Effect.Effect<A, E, R>,
) => effect.pipe(Effect.provide(Layer.fresh(RequestLayer)));

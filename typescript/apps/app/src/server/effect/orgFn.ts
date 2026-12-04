import { isValidDid, type DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { enterOrg, type OrgContext, requireOrg } from "@/server/group/gate";
import { type Program, runEffect } from "./run";

// The two halves of a group-scoped server function, which every such
// function in ../fns is built from:
//
//   export const listThings = createServerFn({ method: "GET" })
//     .validator(orgInput({ kind: Schema.String }))
//     .handler(orgFn("things.list", ({ did, org }, { kind }) => ...));
//
// orgInput decodes the input, which always names the group. orgFn checks
// the signed-in member belongs to it (requireOrg, from the memberships index) and runs the function's
// Effect with the member and the group in hand, on runEffect's runtime.
//
// They are plain functions rather than a createMiddleware: a middleware's
// server step would run requireOrg in a runEffect of its own, apart from
// the handler's, so the two would build the request's services twice and
// share none of its per-request reads. TanStack Start's compiler strips a
// server function's validator and handler from the client bundle, and with
// them every use of this module, which reaches server-only services; it
// must only ever be used inside them.

// Did decodes a DID-shaped string as a DidString.
export const Did = Schema.String.pipe(
  Schema.refine((s): s is DidString => isValidDid(s)),
);

// OrgInput is the input every group-scoped server function takes.
export const OrgInput = Schema.Struct({ org: Schema.String });

// orgInput is a validator for OrgInput with the function's own fields.
export const orgInput = <
  const F extends Readonly<
    Record<string, Schema.Constraint & Schema.ConstraintDecoder<unknown>>
  > = {},
>(
  fields: F = {} as F,
) => Schema.decodeUnknownSync(Schema.Struct({ ...OrgInput.fields, ...fields }));

export type { OrgContext };

// orgFn is a group-scoped server function's handler, named name in logs and
// spans.
export const orgFn =
  <I extends { readonly org: string }, A>(
    name: string,
    f: (ctx: OrgContext, input: I) => Program<A>,
  ) =>
  ({ data }: { data: I }): Promise<A> =>
    runEffect(
      name,
      requireOrg(data.org).pipe(Effect.flatMap((ctx) => f(ctx, data))),
    );

// enterOrgFn is orgFn gated by enterOrg, the authoritative membership check
// made when the member switches to a group. Only getGroup uses it: the
// g.$org layout loads it when the member enters the group.
export const enterOrgFn =
  <I extends { readonly org: string }, A>(
    name: string,
    f: (ctx: OrgContext, input: I) => Program<A>,
  ) =>
  ({ data }: { data: I }): Promise<A> =>
    runEffect(
      name,
      enterOrg(data.org).pipe(Effect.flatMap((ctx) => f(ctx, data))),
    );

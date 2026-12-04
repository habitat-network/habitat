import { isValidDid, type DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { type OrgContext, requireOrg } from "@/server/group/gate";
import type { AppError } from "./errors";
import { type AppServices, type Program, runEffect } from "./run";
import type { CurrentSession } from "./services";

// The two halves of a group-scoped server function, which every such
// function in ../fns is built from:
//
//   export const listThings = createServerFn({ method: "GET" })
//     .validator(orgInput({ kind: Schema.String }))
//     .handler(orgFn("things.list", function* ({ did, org }, { kind }) { ... }));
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

// orgInput is a validator for OrgInput with the function's own fields. Its
// parameter is typed as the input the schema decodes, so a caller's data is
// checked (and a query can be built from it, see serverFnQueryOptions).
export const orgInput = <
  const F extends Readonly<
    Record<string, Schema.Constraint & Schema.ConstraintDecoder<unknown>>
  > = {},
>(
  fields: F = {} as F,
) => {
  const schema = Schema.Struct({ ...OrgInput.fields, ...fields });
  const decode = Schema.decodeUnknownSync(schema);
  return (input: (typeof schema)["Encoded"]) => decode(input);
};

export type { OrgContext };

// orgFn is a group-scoped server function's handler, named name in logs and
// spans. Its body is a generator, as Effect.gen takes, given the member and
// the group. gate is the membership check it starts with: requireOrg (the
// memberships index) unless the function says otherwise. Only getGroup
// passes enterOrg, the authoritative check made when the member switches to
// a group.
export const orgFn =
  <I extends { readonly org: string }, A>(
    name: string,
    body: (
      ctx: OrgContext,
      input: I,
    ) => Generator<
      Effect.Effect<unknown, AppError, AppServices | CurrentSession>,
      A,
      never
    >,
    gate: (org: string) => Program<OrgContext> = requireOrg,
  ) =>
  ({ data }: { data: I }): Promise<A> =>
    runEffect(
      name,
      gate(data.org).pipe(
        Effect.flatMap((ctx) => Effect.gen(() => body(ctx, data))),
      ),
    );

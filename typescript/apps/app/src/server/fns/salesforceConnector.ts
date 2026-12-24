import { createServerFn } from "@tanstack/react-start";
import { Effect, Schema } from "effect";
import { orgFn, orgInput } from "@/server/effect/orgFn";

// The Salesforce connector's setup (src/server/connectors/salesforce.ts,
// which also has the bodies of these functions). An admin starts it by
// authorizing the group with the connectors' scopes, then picks the
// Salesforce org and the objects to mirror. It reads with the members' own
// connections, so every member sees the first function and shares, or stops
// sharing, their own; the lists and the other functions are for those who
// configure connectors.

const salesforceModule = () =>
  Effect.promise(() => import("@/server/connectors/salesforce"));

export const getSalesforceConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.salesforce.get", function* ({ did, org }) {
      const mod = yield* salesforceModule();
      return yield* mod.salesforceView(did, org);
    }),
  );

export const setMySalesforceShared = createServerFn({ method: "POST" })
  .validator(orgInput({ id: Schema.String, shared: Schema.Boolean }))
  .handler(
    orgFn("connectors.salesforce.share", function* ({ did, org }, data) {
      const mod = yield* salesforceModule();
      return yield* mod.shareMySalesforce(did, org, data.id, data.shared);
    }),
  );

// setSalesforceOrg picks the org to mirror; replaces is the one mirrored
// until now, whose records are removed. refused is why the default objects
// were not chosen with it.
export const setSalesforceOrg = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      id: Schema.String,
      replaces: Schema.NullOr(Schema.String),
    }),
  )
  .handler(
    orgFn("connectors.salesforce.org", function* ({ did, org }, data) {
      const mod = yield* salesforceModule();
      return yield* mod.chooseSalesforceOrg(did, org, data.id, data.replaces);
    }),
  );

// setSalesforceObjects chooses the objects to mirror of the org that the
// page shows as mirrored; removes is those of them until now whose records
// are removed.
export const setSalesforceObjects = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      mirrored: Schema.String,
      objects: Schema.Array(Schema.String),
      removes: Schema.Array(Schema.String),
    }),
  )
  .handler(
    orgFn("connectors.salesforce.objects", function* ({ did, org }, data) {
      const mod = yield* salesforceModule();
      return yield* mod.chooseSalesforceObjects(
        did,
        org,
        data.mirrored,
        data.objects,
        data.removes,
      );
    }),
  );

export const syncSalesforceConnector = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.salesforce.sync", function* ({ did, org }) {
      const mod = yield* salesforceModule();
      return yield* mod.syncSalesforce(did, org);
    }),
  );

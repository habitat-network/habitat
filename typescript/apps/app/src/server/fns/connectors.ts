import { createServerFn } from "@tanstack/react-start";
import { Schema } from "effect";
import {
  chooseGongSince,
  chooseSalesforceObjects,
  chooseSalesforceOrg,
  gongView,
  linkUsers,
  listConnectors,
  notionView,
  salesforceView,
  setMyShared,
  sourceView,
  startSetup,
  syncConnector,
} from "@/server/connectorViews";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";

// Connectors, which mirror an outside source into the group's spaces. Another
// service runs them (src/server/connectors.ts); what these functions do is in
// src/server/connectorViews.ts.
//
// An admin sets up each on its own. At pear's consent page they connect the
// source, or pick the connection to use, and the service starts the connector.
// Neither the app nor the service sees the source's key: pear adds it to each
// request to the source.

// getConnectors is the connectors there are, and where each stands in the
// group. Any member may ask.
export const getConnectors = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.list", function* ({ did, org }) {
      return yield* listConnectors(did, org);
    }),
  );

export const startConnectorSetup = createServerFn({ method: "POST" })
  .validator(orgInput({ connector: Schema.String }))
  .handler(
    orgFn("connectors.setup", function* ({ did, org }, { connector }) {
      return yield* startSetup(did, org, connector);
    }),
  );

export const getSourceConnector = createServerFn({ method: "GET" })
  .validator(
    orgInput({
      connector: Schema.Literals(["slack", "github", "drive", "reference"]),
    }),
  )
  .handler(
    orgFn("connectors.get", function* ({ did, org }, { connector }) {
      return yield* sourceView(did, org, connector);
    }),
  );

export const linkConnectorUsers = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      connector: Schema.String,
      // By source user ID, null to unlink one.
      changes: Schema.Record(Schema.String, Schema.NullOr(Did)),
    }),
  )
  .handler(
    orgFn("connectors.link", function* ({ did, org }, data) {
      return yield* linkUsers(did, org, data.connector, data.changes);
    }),
  );

export const syncConnectorNow = createServerFn({ method: "POST" })
  .validator(orgInput({ connector: Schema.String }))
  .handler(
    orgFn("connectors.sync", function* ({ did, org }, { connector }) {
      return yield* syncConnector(did, org, connector);
    }),
  );

export const getGongConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.gong.get", function* ({ did, org }) {
      return yield* gongView(did, org);
    }),
  );

// setGongSince sets how far back calls are mirrored: an ISO date-time.
export const setGongSince = createServerFn({ method: "POST" })
  .validator(orgInput({ since: Schema.String }))
  .handler(
    orgFn("connectors.gong.since", function* ({ did, org }, { since }) {
      return yield* chooseGongSince(did, org, since);
    }),
  );

export const getNotionConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.notion.get", function* ({ did, org }) {
      return yield* notionView(did, org);
    }),
  );

export const getSalesforceConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.salesforce.get", function* ({ did, org }) {
      return yield* salesforceView(did, org);
    }),
  );

// setMyConnectionShared lets the org's connectors read with the caller's own
// connection, or stops them.
export const setMyConnectionShared = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      connector: Schema.Literals(["notion", "salesforce"]),
      id: Schema.String,
      shared: Schema.Boolean,
    }),
  )
  .handler(
    orgFn("connectors.share", function* ({ did, org }, data) {
      return yield* setMyShared(did, org, data.connector, data.id, data.shared);
    }),
  );

// setSalesforceOrg picks the org to mirror; replaces is the one mirrored until
// now, whose records are removed.
export const setSalesforceOrg = createServerFn({ method: "POST" })
  .validator(
    orgInput({ id: Schema.String, replaces: Schema.NullOr(Schema.String) }),
  )
  .handler(
    orgFn("connectors.salesforce.org", function* ({ did, org }, data) {
      return yield* chooseSalesforceOrg(did, org, data.id, data.replaces);
    }),
  );

// setSalesforceObjects chooses the objects to mirror of the org that the page
// shows as mirrored; removes is those of them until now whose records are
// removed.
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
      return yield* chooseSalesforceObjects(
        did,
        org,
        data.mirrored,
        data.objects,
        data.removes,
      );
    }),
  );

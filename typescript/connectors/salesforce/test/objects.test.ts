import { readdirSync, readFileSync } from "node:fs";

import { Lexicons, type LexiconDoc } from "@atproto/lexicon";
import { describe, expect, it } from "vitest";

import {
  collectionOf,
  DEFAULT_OBJECTS,
  listFilter,
  NOT_OFFERED,
  objectRecord,
  offered,
  recordValue,
  viewOf,
  type Describe,
  type DescribeField,
  type ObjectSummary,
} from "../src/objects.ts";

const DIR = new URL("../../../../lexicons/network/habitat/connector/salesforce/", import.meta.url);
const NS = "network.habitat.connector.salesforce";
const docs = readdirSync(DIR).map((f) => JSON.parse(readFileSync(new URL(f, DIR), "utf8")) as any);
const recordNames = docs
  .filter((d) => d.defs.main?.type === "record" && d.id !== `${NS}.identity`)
  .map((d) => d.id as string)
  .sort();
const spaceCollections: string[] = docs.find((d) => d.id === `${NS}.records`).defs.main.collections;
// The lexicon package knows no "space" definitions.
const lexicons = new Lexicons(docs.filter((d) => d.defs.main?.type !== "space") as LexiconDoc[]);

const object = (name: string, more: Partial<ObjectSummary> = {}): ObjectSummary => ({
  name,
  label: name,
  custom: name.endsWith("__c"),
  queryable: true,
  ...more,
});

const field = (name: string, type: string, more: Partial<DescribeField> = {}): DescribeField => ({
  name,
  type,
  label: name,
  ...more,
});

const BASE = [field("Id", "id"), field("SystemModstamp", "datetime")];
const sobject = (
  name: string,
  fields: DescribeField[],
  more: Partial<Describe> = {},
): Describe => ({
  ...object(name),
  fields: [...BASE, ...fields],
  ...more,
});

describe("objects", () => {
  it("offers no history, share, feed, tag, event, metadata, big or external object", () => {
    const no = [
      "AccountHistory",
      "OpportunityFieldHistory",
      "AccountShare",
      "AccountFeed",
      "AccountTag",
      "AccountChangeEvent",
      "LoginEvent",
      "Invoice__History",
      "Invoice__Share",
      "Invoice__Feed",
      "Invoice__Tag",
      "Invoice__ChangeEvent",
      "Shipped__e",
      "Setting__mdt",
      "Archive__b",
      "Remote__x",
      ...NOT_OFFERED,
    ];
    expect(no.filter((n) => offered(object(n)))).toEqual([]);
    expect(offered(object("Account", { queryable: false }))).toBe(false);
    expect(offered(object("Account", { deprecatedAndHidden: true }))).toBe(false);
    expect(offered(object("Prefs__c", { customSetting: true }))).toBe(false);
    const yes = [...DEFAULT_OBJECTS, "Invoice__c", "Price_Tag__c", "Launch_Event__c", "Asset"];
    expect(yes.filter((n) => !offered(object(n)))).toEqual([]);
    expect(DEFAULT_OBJECTS).toHaveLength(17);
    expect([...NOT_OFFERED]).toEqual([
      "ContentDocumentLink",
      "FeedItem",
      "FeedComment",
      "CollaborationGroup",
      "ForecastingItem",
    ]);
  });

  it("gives Opportunity its own lexicon and Invoice__c record", () => {
    expect(collectionOf("Opportunity")).toBe(`${NS}.opportunity`);
    expect(collectionOf("OpportunityLineItem")).toBe(`${NS}.opportunityLineItem`);
    expect(collectionOf("Pricebook2")).toBe(`${NS}.pricebook2`);
    expect(collectionOf("Invoice__c")).toBe(`${NS}.record`);
    // Lexicons that are not a Salesforce object's.
    for (const n of ["Identity", "Identities", "Records", "Defs", "Object", "Record"]) {
      expect(collectionOf(n)).toBe(`${NS}.record`);
    }
  });

  it("puts records only in collections the space type lists, which are the record lexicons", () => {
    expect([...spaceCollections].sort()).toEqual(recordNames);
    const own = recordNames.filter((n) => n !== `${NS}.object` && n !== `${NS}.record`);
    const names = own
      .map((n) => n.slice(NS.length + 1))
      .map((n) => n[0]!.toUpperCase() + n.slice(1));
    expect(names.map(collectionOf)).toEqual(own);
    const others = ["Invoice__c", "Individual", "account", "Identity", "Records", "constructor"];
    for (const n of [...DEFAULT_OBJECTS, ...others]) {
      expect(spaceCollections).toContain(collectionOf(n));
    }
  });

  it("lists tasks and events of the last year only, and no private event", () => {
    expect(listFilter("Task")).toBe("CreatedDate = LAST_N_DAYS:365");
    expect(listFilter("Event")).toBe("CreatedDate = LAST_N_DAYS:365 AND IsPrivate = false");
    expect(listFilter("Account")).toBeUndefined();
  });
});

describe("views", () => {
  const opportunity = sobject("Opportunity", [
    field("Name", "string"),
    field("Amount", "currency"),
    field("Score__c", "double", { calculated: true, calculatedFormula: "Amount * 2" }),
    field("Lines__c", "double", { calculated: true, calculatedFormula: null }),
    field("Secret__c", "encryptedstring"),
    field("Body", "base64"),
    field("LastViewedDate", "datetime"),
    field("LastReferencedDate", "datetime"),
    field("MayEdit", "boolean"),
    field("UserRecordAccessId", "reference"),
    field("IsPriorityRecord", "boolean"),
    field("HasPrivateFieldsAccess", "boolean"),
  ]);

  it("mirrors no formula, roll-up, encrypted, base64 or per-user field", async () => {
    const view = (await viewOf(opportunity))!;
    expect(view.fields).toEqual(["Amount", "Id", "Name", "SystemModstamp"]);
    expect(view.dropped).toEqual([
      "Body",
      "HasPrivateFieldsAccess",
      "IsPriorityRecord",
      "LastReferencedDate",
      "LastViewedDate",
      "Lines__c",
      "MayEdit",
      "Score__c",
      "Secret__c",
      "UserRecordAccessId",
    ]);
  });

  it("gives two people the same view when only labels differ", async () => {
    const french: Describe = {
      ...opportunity,
      label: "Opportunité",
      fields: opportunity.fields.map((f) => ({ ...f, label: `${f.name} (fr)` })).reverse(),
    };
    expect(await viewOf(french)).toEqual(await viewOf(opportunity));
    const less = { ...opportunity, fields: opportunity.fields.filter((f) => f.name !== "Amount") };
    expect((await viewOf(less))!.hash).not.toBe((await viewOf(opportunity))!.hash);
  });

  it("has no view of an object that cannot be queried, or lacks Id or SystemModstamp", async () => {
    expect(await viewOf({ ...opportunity, queryable: false })).toBeUndefined();
    for (const name of ["Id", "SystemModstamp"]) {
      const fields = opportunity.fields.filter((f) => f.name !== name);
      expect(await viewOf({ ...opportunity, fields })).toBeUndefined();
    }
  });

  it("names dropped fields, no child relationships and no hidden field in the object record", async () => {
    const d = {
      ...opportunity,
      childRelationships: [{ childSObject: "Hidden__c", field: "Opportunity__c" }],
    };
    const view = (await viewOf(d))!;
    const all = objectRecord(d, view) as any;
    expect(all.fields.map((f: any) => f.name)).toEqual([...view.fields, ...view.dropped].sort());
    expect(all.fields.find((f: any) => f.name === "Score__c")).toMatchObject({ calculated: true });
    expect(JSON.stringify(all)).not.toMatch(/childRelationships|Hidden__c|Amount \* 2/);
    // A field some reader of the view cannot see is left out by leaving it out of the view given.
    const shared = objectRecord(d, { ...view, dropped: ["Body"] }) as any;
    expect(shared.fields.map((f: any) => f.name)).toEqual([...view.fields, "Body"].sort());
  });
});

describe("values", () => {
  const account = sobject(
    "Account",
    [
      field("Name", "string", {
        nameField: true,
        length: 255,
        inlineHelpText: null,
        relationshipName: null,
      }),
      field("AnnualRevenue", "currency", { precision: 18, scale: 2 }),
      field("NumberOfEmployees", "int"),
      field("BillingAddress", "address"),
      field("Where__c", "location"),
      field("OwnerId", "reference", { referenceTo: ["User"], relationshipName: "Owner" }),
      field("Rating", "picklist", {
        picklistValues: [
          { value: "Hot", label: "Hot", active: true, defaultValue: false, validFor: null },
        ],
      }),
    ],
    {
      labelPlural: "Accounts",
      keyPrefix: "001",
      recordTypeInfos: [
        {
          recordTypeId: "012000000000000AAA",
          name: "Master",
          developerName: "Master",
          active: true,
          master: true,
          available: true,
          urls: { layout: "/x" },
        },
      ],
    },
  );
  const raw = {
    attributes: {
      type: "Account",
      url: "/services/data/v64.0/sobjects/Account/001000000000001AAA",
    },
    Id: "001000000000001AAA",
    Name: "Acme",
    AnnualRevenue: 1250.75,
    NumberOfEmployees: 12,
    Rating: null,
    BillingAddress: {
      city: "Paris",
      state: null,
      latitude: 48,
      longitude: 2.35,
      geocodeAccuracy: null,
    },
    Where__c: { latitude: 48, longitude: 2.35 },
    SystemModstamp: "2026-12-01T00:00:00.000+0000",
  };

  it("makes object and record values their lexicons accept", async () => {
    const record = objectRecord(account, (await viewOf(account))!);
    lexicons.assertValidRecord(`${NS}.object`, { $type: `${NS}.object`, ...record });
    expect(record).toMatchObject({
      name: "Account",
      label: "Account",
      custom: false,
      keyPrefix: "001",
    });

    const value = recordValue(account, raw);
    expect(value).toEqual({
      ...raw,
      AnnualRevenue: "1250.75",
      Rating: undefined,
      BillingAddress: { city: "Paris", latitude: "48", longitude: "2.35" },
      Where__c: { latitude: "48", longitude: "2.35" },
    });
    expect(value).not.toHaveProperty("Rating");
    lexicons.assertValidRecord(`${NS}.account`, { $type: `${NS}.account`, ...value });
    lexicons.assertValidRecord(`${NS}.record`, { $type: `${NS}.record`, ...value });
  });

  it("keeps a whole amount a string too, as the lexicons say", () => {
    // JSON has one kind of number: Salesforce's 5000.0 arrives as 5000.
    const value = recordValue(account, { ...raw, AnnualRevenue: 5000 });
    expect(value).toMatchObject({ AnnualRevenue: "5000", NumberOfEmployees: 12 });
    lexicons.assertValidRecord(`${NS}.account`, { $type: `${NS}.account`, ...value });
  });
});

// Which Salesforce objects are mirrored, which of their fields, and where they
// go. Pure: what a connection sees comes in as Salesforce's describe answers.

import { toRecordValue, withoutNulls } from "@habitat-network/connector-sdk";

/** An object, as Salesforce's global describe lists it. */
export interface ObjectSummary {
  name: string;
  label: string;
  labelPlural?: string;
  keyPrefix?: string | null;
  custom: boolean;
  customSetting?: boolean;
  queryable: boolean;
  deprecatedAndHidden?: boolean;
  [k: string]: unknown;
}

/** One field of an object's describe. */
export interface DescribeField {
  name: string;
  type: string;
  label?: string;
  /** A formula or a roll-up. */
  calculated?: boolean;
  [k: string]: unknown;
}

/** An object's describe: only the fields the caller may read. */
export interface Describe extends ObjectSummary {
  fields: DescribeField[];
}

/** On when an org starts mirroring. */
export const DEFAULT_OBJECTS: readonly string[] = [
  "Account",
  "Contact",
  "Lead",
  "Opportunity",
  "OpportunityLineItem",
  "OpportunityContactRole",
  "Case",
  "CaseComment",
  "Task",
  "Event",
  "Campaign",
  "CampaignMember",
  "Product2",
  "Contract",
  "Quote",
  "Order",
  "User",
];

/**
 * An ordinary member cannot list the first three: they need a filter, or View
 * All Data. The last two hold values that depend on who asks: a private
 * group's information shows only to its members, and a forecast's amounts
 * follow the viewer's forecast role.
 */
export const NOT_OFFERED: readonly string[] = [
  "ContentDocumentLink",
  "FeedItem",
  "FeedComment",
  "CollaborationGroup",
  "ForecastingItem",
];

export const NS = "network.habitat.connector.salesforce";

/** The objects with a lexicon of their own (lexicons/network/habitat/connector/salesforce). */
const OWN_LEXICON: ReadonlySet<string> = new Set(
  `
  Account AccountContactRelation AccountTeamMember Asset Attachment Campaign CampaignMember Case
  CaseComment CaseHistory CaseTeamMember CollaborationGroup CollaborationGroupMember Contact
  ContentDocument ContentDocumentLink ContentNote ContentVersion Contract ContractLineItem
  Dashboard EmailMessage EmailMessageRelation Entitlement Event EventRelation FeedComment
  FeedItem ForecastingItem ForecastingQuota Group GroupMember Lead Note Opportunity
  OpportunityContactRole OpportunityFieldHistory OpportunityHistory OpportunityLineItem
  OpportunitySplit OpportunityTeamMember Order OrderItem Partner Pricebook2 PricebookEntry
  Product2 Profile Quote QuoteLineItem RecordType Report ServiceContract Solution Task Topic
  TopicAssignment User UserRole VoiceCall WorkOrder WorkOrderLineItem
  `
    .trim()
    .split(/\s+/),
);

/** The collection an object's records go in: its own lexicon's, else `record`. */
export function collectionOf(object: string): string {
  if (!OWN_LEXICON.has(object)) return `${NS}.record`;
  return `${NS}.${object[0]!.toLowerCase()}${object.slice(1)}`;
}

/**
 * Names of objects that only accompany another (its history, sharing, feed,
 * tags and change events), and of event monitoring's objects. Event itself, a
 * meeting, is not one, and custom objects end in __c whatever they are called.
 */
const COMPANION = /.(History|Share|Feed|Tag|Event|EventStream|EventStore)$/;
/** Platform events, custom metadata, big objects and external objects. */
const NOT_RECORDS = /__(e|mdt|b|x)$/;

/** Whether an admin may choose the object. */
export function offered(o: ObjectSummary): boolean {
  return (
    o.queryable === true &&
    o.deprecatedAndHidden !== true &&
    // Settings of the org's own code, not records of its business.
    o.customSetting !== true &&
    !NOT_OFFERED.includes(o.name) &&
    !COMPANION.test(o.name) &&
    !NOT_RECORDS.test(o.name)
  );
}

/**
 * What every query for the object's records adds. Tasks and events are kept
 * for a year. Private events are left out: Salesforce shows people different
 * details of them.
 */
export function listFilter(object: string): string | undefined {
  const lastYear = "CreatedDate = LAST_N_DAYS:365";
  if (object === "Task") return lastYear;
  if (object === "Event") return `${lastYear} AND IsPrivate = false`;
  return undefined;
}

/** The fields of an object someone reads: people with one hash may share a copy. */
export interface View {
  /** Of `fields` alone: `dropped`, and labels, may differ between people with one hash. */
  hash: string;
  /** Names, sorted. */
  fields: string[];
  /** Readable fields that are not mirrored; names, sorted. */
  dropped: string[];
}

/** They say something about whoever asked, not about the record. */
const PER_USER = new Set([
  "LastViewedDate",
  "LastReferencedDate",
  "MayEdit",
  "UserRecordAccessId",
  "IsPriorityRecord",
  "HasPrivateFieldsAccess",
]);

/**
 * Whether two people who read the field are sure to read the same value: a
 * formula may depend on who asks, and Salesforce masks encrypted text for
 * some. base64 fields hold file contents, which are not mirrored.
 */
const mirrored = (f: DescribeField) =>
  f.calculated !== true &&
  f.type !== "encryptedstring" &&
  f.type !== "base64" &&
  !PER_USER.has(f.name);

/**
 * The error of an object that Salesforce described, but of which no view can be made. For the page,
 * which has words for it.
 */
export const SHOWS_TOO_LITTLE = "SHOWS_TOO_LITTLE";

/** What the caller of this describe reads; undefined when it cannot be mirrored for them. */
export async function viewOf(d: Describe): Promise<View | undefined> {
  const fields = d.fields.filter(mirrored).map((f) => f.name).sort();
  if (!d.queryable || !["Id", "SystemModstamp"].every((f) => fields.includes(f))) return undefined;
  const dropped = d.fields.filter((f) => !mirrored(f)).map((f) => f.name).sort();
  const bytes = new TextEncoder().encode(fields.join(","));
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", bytes));
  const hash = Array.from(digest, (b) => b.toString(16).padStart(2, "0")).join("");
  return { hash, fields, dropped };
}

/** Whether the view has all fields of the other, and more. */
export const hasMore = (now: View, had: View) =>
  now.hash !== had.hash && had.fields.every((f) => now.fields.includes(f));

function pick(from: Record<string, unknown>, names: string[]): Record<string, unknown> {
  return Object.fromEntries(names.filter((n) => n in from).map((n) => [n, from[n]]));
}

const picks = (list: unknown, names: string[]) =>
  Array.isArray(list) ? list.map((x) => pick(x as Record<string, unknown>, names)) : undefined;

const OBJECT =
  "name label labelPlural keyPrefix custom customSetting queryable replicateable searchable";
const FIELD =
  "name label type inlineHelpText length precision scale custom calculated nameField nillable " +
  "relationshipName referenceTo";

const PICKLIST = ["value", "label", "active", "defaultValue"];
const RECORD_TYPE = ["recordTypeId", "name", "developerName", "active", "master"];

/**
 * The part of a describe that objectRecord and recordValue read, to be stored: a whole one can take
 * megabytes, most of it child relationships and what screens are drawn from.
 */
export function usedOf(d: Describe): Describe {
  return {
    ...pick(d, OBJECT.split(" ")),
    recordTypeInfos: picks(d.recordTypeInfos, RECORD_TYPE),
    fields: d.fields.map((f) => ({
      ...pick(f, FIELD.split(" ")),
      picklistValues: picks(f.picklistValues, PICKLIST),
    })),
  } as unknown as Describe;
}

/**
 * The object's schema, for the people of one view. It describes the view's
 * fields and, so that nobody looks for them in vain, its dropped ones, whose
 * type or `calculated` says why they are missing. Dropped fields are not part
 * of the hash: for people who drop different ones, give a view with only
 * those that all of them drop, or the record names a field some cannot see.
 */
export function objectRecord(d: Describe, view: View): Record<string, unknown> {
  const names = new Set([...view.fields, ...view.dropped]);
  const fields = d.fields
    .filter((f) => names.has(f.name))
    .sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))
    .map((f) => ({
      ...pick(f, FIELD.split(" ")),
      picklistValues: picks(f.picklistValues, PICKLIST),
    }));
  const recordTypeInfos = picks(d.recordTypeInfos, RECORD_TYPE);
  const record = { ...pick(d, OBJECT.split(" ")), fields, recordTypeInfos };
  return withoutNulls(toRecordValue(record)) as Record<string, unknown>;
}

const DECIMAL = new Set(["currency", "double", "percent"]);
const COMPOUND = new Set(["address", "location"]);

/** Numbers as strings; in a compound value, its latitude and longitude. */
function decimals(v: unknown): unknown {
  if (typeof v === "number") return String(v);
  if (!v || typeof v !== "object" || Array.isArray(v)) return v;
  return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, decimals(x)]));
}

/**
 * A fetched record as its lexicon has it. toRecordValue alone would keep 5000
 * a number and make 5000.5 a string, as JSON does not tell 5000.0 from 5000;
 * the field's type does, so a decimal is always a string.
 */
export function recordValue(d: Describe, record: Record<string, unknown>): Record<string, unknown> {
  const types = new Map(d.fields.map((f) => [f.name, f.type]));
  const out: Record<string, unknown> = {};
  for (const [name, v] of Object.entries(record)) {
    const type = types.get(name) ?? "";
    out[name] = DECIMAL.has(type) || COMPOUND.has(type) ? decimals(v) : v;
  }
  return withoutNulls(toRecordValue(out)) as Record<string, unknown>;
}

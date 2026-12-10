// The app's D1 schema: what Chalk (docs, comments, sharing) and Drop
// (files) each kept in their own database, plus the OAuth and space-sync
// tables every Worker app shares.

import {
  customType,
  sqliteTable,
  text,
  integer,
  index,
  primaryKey,
} from "drizzle-orm/sqlite-core";

// bytes is a BLOB column read back as a plain Uint8Array. drizzle's own
// blob({ mode: "buffer" }) hands back a Node Buffer instead, which TanStack
// Start's server-function serializer (seroval) doesn't accept, and D1
// itself returns a blob as an ArrayBuffer or array of numbers depending on
// the query path — new Uint8Array accepts either.
const bytes = customType<{
  data: Uint8Array;
  driverData: ArrayBuffer | number[];
}>({
  dataType: () => "blob",
  fromDriver: (value) => new Uint8Array(value),
});

export const docs = sqliteTable(
  "docs",
  {
    spaceUri: text("space_uri").primaryKey(),
    docId: text("doc_id").notNull().unique(),
    ownerDid: text("owner_did").notNull(),
    title: text("title").notNull(),
    updatedAt: integer("updated_at").notNull(),
    // Who created the doc and when (ms since the epoch), from its
    // network.habitat.docs.info record. Null for docs created before that
    // record existed, and until it syncs in.
    createdBy: text("created_by"),
    createdAt: integer("created_at"),
  },
  (t) => [index("docs_owner_updated").on(t.ownerDid, t.updatedAt)],
);

// docAccess mirrors network.habitat.relationship.userRelation records synced
// from the doc spaces (see sink.ts's handleUserRelation): one row per live
// grant, keyed by (subjectDid, spaceUri) since a user holds at most one role
// on a given space. The relation record's own URI is kept as a plain column
// (indexed, not the key) purely so a delete tombstone — which carries only
// that URI, not the subject — can still look up which row to remove. Every
// role implies at least reader, so a row's mere presence is "this subject
// can see this doc" — the relation column isn't otherwise consulted yet.
export const docAccess = sqliteTable(
  "doc_access",
  {
    subjectDid: text("subject_did").notNull(),
    spaceUri: text("space_uri").notNull(),
    uri: text("uri").notNull(),
    relation: text("relation").notNull(),
    updatedAt: integer("updated_at").notNull(),
  },
  (t) => [
    primaryKey({ columns: [t.subjectDid, t.spaceUri] }),
    index("doc_access_uri").on(t.uri),
  ],
);

// docOrgAccess mirrors the network.habitat.relationship.spaceRelation
// records that grant a whole org access to a doc — the ones whose subject is
// that org's own members space (atgrp.membersSpace),
// which is how "share with everyone at <org>" is expressed. One row per
// (orgDid, spaceUri): an org holds at most one relation on a given doc.
// Like doc_access, the relation record's own URI is kept as an indexed
// column rather than the key, so a delete tombstone — which carries only
// that URI, not the subject — can still find the row to remove.
export const docOrgAccess = sqliteTable(
  "doc_org_access",
  {
    orgDid: text("org_did").notNull(),
    spaceUri: text("space_uri").notNull(),
    uri: text("uri").notNull(),
    relation: text("relation").notNull(),
    updatedAt: integer("updated_at").notNull(),
  },
  (t) => [
    primaryKey({ columns: [t.orgDid, t.spaceUri] }),
    index("doc_org_access_uri").on(t.uri),
  ],
);

// comments holds a doc's comment *threads* — one row per root
// network.habitat.docs.comment record, which is the only record that
// carries an anchor (a pair of encoded Yjs relative positions, per that
// lexicon's comment) into the doc's CRDT state; replies don't repeat it,
// they just point back at the root by strongRef (see commentReplies
// below). Comments live in their own table rather than alongside docs
// because they're their own space's records: each doc has a companion
// comments space (type "network.habitat.docs.comments", same owner and
// space key as the doc — see commentsSpaceUri in src/server/comments.ts),
// whose readers/writers are inherited from the doc space via
// spaceRelation records.
//
// Keyed by the record's own AT-URI, which is what the syncer delivers on
// both a write and a delete. cid is stored alongside so a reply
// can build the com.atproto.repo.strongRef it needs to reference this
// comment without an extra read. docSpaceUri (not the
// comments space's URI) is stored so listing a doc's comments is a single
// indexed lookup keyed by the same docId the rest of chalk passes around.
export const comments = sqliteTable(
  "comments",
  {
    uri: text("uri").primaryKey(),
    cid: text("cid").notNull(),
    docSpaceUri: text("doc_space_uri").notNull(),
    authorDid: text("author_did").notNull(),
    body: text("body").notNull(),
    anchorStart: bytes("anchor_start").notNull(),
    anchorEnd: bytes("anchor_end").notNull(),
    quotedText: text("quoted_text"),
    createdAt: integer("created_at").notNull(),
  },
  (t) => [index("comments_doc_created").on(t.docSpaceUri, t.createdAt)],
);

// commentReplies mirrors network.habitat.docs.commentReply records — a
// reply within a thread, referencing its root comment record by strongRef
// (commentUri/commentCid) rather than carrying its own anchor. Keyed by
// the reply's own URI, same reasoning as comments above.
export const commentReplies = sqliteTable(
  "comment_replies",
  {
    uri: text("uri").primaryKey(),
    docSpaceUri: text("doc_space_uri").notNull(),
    commentUri: text("comment_uri").notNull(),
    authorDid: text("author_did").notNull(),
    body: text("body").notNull(),
    createdAt: integer("created_at").notNull(),
  },
  (t) => [index("comment_replies_thread").on(t.docSpaceUri, t.commentUri)],
);

// --- Orgs --------------------------------------------------------------------

// connectedOrgs records the orgs this deployment holds an OAuth session for
// — one row per org, not per member: any admin's connection serves every
// member. The name is cached from the org's profile at connect time so the
// org picker doesn't re-read it on every load.
export const connectedOrgs = sqliteTable("connected_orgs", {
  orgDid: text("org_did").primaryKey(),
  name: text("name").notNull(),
  connectedBy: text("connected_by").notNull(),
  connectedAt: integer("connected_at").notNull(),
});

// --- File index (the syncer's SyncSink, src/server/sink.ts) -----------------

// files is the synced view of every network.habitat.drop.file record, which
// is what the file list reads. Keyed by the record's own URI; `cid` is the
// record's CID so a replayed batch (delivery is at-least-once) is a no-op
// update. orgDid is the space authority — each file is its own org space.
// blobCid is the CID of the file's blob in its space (see api.download.ts).
export const files = sqliteTable(
  "files",
  {
    uri: text("uri").primaryKey(),
    cid: text("cid").notNull(),
    space: text("space").notNull(),
    repo: text("repo").notNull(),
    orgDid: text("org_did").notNull(),
    name: text("name").notNull(),
    blobCid: text("blob_cid").notNull(),
    mimeType: text("mime_type").notNull(),
    size: integer("size").notNull(),
    uploadedBy: text("uploaded_by"),
    createdAt: integer("created_at").notNull(),
  },
  (t) => [
    index("files_org_created").on(t.orgDid, t.createdAt),
    index("files_space_repo").on(t.space, t.repo),
  ],
);

// apps mirrors the network.habitat.apps.app records synced from each group's
// app spaces (see src/server/apps/sink.ts): one row per deployed app, at its
// current version. host is the app's run URL label (<slug>-<skey>), which is
// how the runner finds the app a request is for.
export const apps = sqliteTable(
  "apps",
  {
    uri: text("uri").primaryKey(),
    cid: text("cid").notNull(),
    space: text("space").notNull(),
    repo: text("repo").notNull(),
    orgDid: text("org_did").notNull(),
    host: text("host").notNull(),
    name: text("name").notNull(),
    slug: text("slug").notNull(),
    description: text("description"),
    entrypoint: text("entrypoint").notNull(),
    codeCid: text("code_cid").notNull(),
    codeSize: integer("code_size").notNull(),
    version: integer("version").notNull(),
    compatibilityDate: text("compatibility_date").notNull(),
    createdBy: text("created_by"),
    updatedBy: text("updated_by"),
    createdAt: integer("created_at").notNull(),
    updatedAt: integer("updated_at").notNull(),
  },
  (t) => [
    index("apps_org_updated").on(t.orgDid, t.updatedAt),
    index("apps_host").on(t.host),
    index("apps_space_repo").on(t.space, t.repo),
  ],
);

// --- OAuth (src/server/oauth.ts) -------------------------------------------
//
// The app is its own atproto OAuth client of the Habitat instance. It holds
// sessions for members (everything done on a member's behalf) and for orgs a
// member has connected (creating an org's doc and file spaces, managing their
// sharing, minting their delegation tokens). Both live in oauth_sessions
// keyed by DID. `value` is the session's JSON (token set plus the DPoP private
// key), sealed with APP_CREDENTIALS_KEY (internal/oauthClient/seal.ts), since
// it's a bearer credential for that DID.
export { oauthSessions, oauthStates } from "internal/oauthClient/schema";

// --- Group membership (the syncer's MembershipSink, src/server/members/sink.ts)

// memberships mirrors each group's org.atgrp.membership records,
// synced from its members space: one row per (group, member), with the
// roles the record names. It's what decides whether a member may open a
// group's pages, so a member who leaves or is removed loses access as soon
// as the syncer delivers the record's deletion, with no cached list to go
// stale.
export const memberships = sqliteTable(
  "memberships",
  {
    orgDid: text("org_did").notNull(),
    memberDid: text("member_did").notNull(),
    // A JSON array of role ids.
    roles: text("roles").notNull(),
    updatedAt: integer("updated_at").notNull(),
  },
  (t) => [
    primaryKey({ columns: [t.orgDid, t.memberDid] }),
    index("memberships_member").on(t.memberDid),
  ],
);

// --- Memories (src/server/memories/sink.ts) ----------------------------------

// memories mirrors the network.habitat.memory.note records synced from each
// group's memory spaces: one row per note, keyed by the record's own URI.
// orgDid is the space authority. authorDid is the repo the record lives in,
// never the record's createdBy field: members write to the shared space with
// their own tokens, so createdBy can name anyone, while the repo can't lie.
export const memories = sqliteTable(
  "memories",
  {
    uri: text("uri").primaryKey(),
    spaceUri: text("space_uri").notNull(),
    orgDid: text("org_did").notNull(),
    authorDid: text("author_did").notNull(),
    title: text("title"),
    content: text("content").notNull(),
    client: text("client"),
    createdAt: integer("created_at").notNull(),
  },
  (t) => [index("memories_org_created").on(t.orgDid, t.createdAt)],
);

// memoryAccess mirrors the userRelation grants on memory spaces, the way
// doc_access does for docs: one row per (subjectDid, spaceUri), with the
// relation record's own URI kept as an indexed column so a delete tombstone,
// which carries only that URI, can find the row. Only grants in the space
// authority's repo are mirrored (see the sink).
export const memoryAccess = sqliteTable(
  "memory_access",
  {
    subjectDid: text("subject_did").notNull(),
    spaceUri: text("space_uri").notNull(),
    uri: text("uri").notNull(),
    relation: text("relation").notNull(),
    updatedAt: integer("updated_at").notNull(),
  },
  (t) => [
    primaryKey({ columns: [t.subjectDid, t.spaceUri] }),
    index("memory_access_uri").on(t.uri),
  ],
);

import { createServerFn } from "@tanstack/react-start";
import {
  currentDatetimeString,
  isSpaceRefString,
  isValidDid,
  type DidString,
  type SpaceRefString,
} from "@atproto/syntax";
import { network } from "api";
import { Effect, Schema } from "effect";
import {
  commentsForDoc,
  deleteDocAccess,
  deleteDocOrgAccess,
  docByUri,
  docsFor,
  repliesForDoc,
  upsertDoc,
  upsertDocAccess,
  upsertDocOrgAccess,
  type DocSummary,
} from "@/db";
import {
  commentsSpaceUri,
  ensureCommentsSpace,
  removeComment,
  removeReply,
  toCommentReplyView,
  toCommentView,
  writeComment,
  writeReply,
  type CommentReplyView,
  type CommentView,
  type StrongRef,
} from "@/server/docs/comments.server";
import {
  createDocSpace,
  deleteUserGrant,
  docRole,
  listUserGrants,
  type DocRole,
} from "@/server/docs/docs.server";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import { currentMember } from "@/server/effect/services";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import { AppEnv, Database } from "@/server/effect/services";
import { groupMembersSpace } from "@/server/group/writes";
import { requireConnected } from "@/server/group/connection";
import { getProfiles } from "@/server/group/profile";
import { Xrpc } from "@/server/xrpc/client";
import { spaceRecords } from "@/server/xrpc/records";

// Docs: Chalk's collaborative documents. Each doc is its own space owned by
// the group, edited live through its DocRoom (a Durable Object holding the
// doc's Yjs state), and mirrored into D1 by the syncer so listing docs is
// one query. Sharing is network.habitat.relationship grants on the doc and
// its companion comments space.

export type { CommentReplyView, CommentView, DocRole, DocSummary, StrongRef };

const relationship = network.habitat.relationship;

const DocFields = { docId: Schema.String };

// SharedDocFields name a doc whose grants are read or written, so its id
// has to be a space URI. The other functions take any id, which reads as a
// doc the member has no access to.
const SharedDocFields = {
  docId: Schema.String.pipe(
    Schema.refine((s): s is SpaceRefString => isSpaceRefString(s)),
  ),
};

// The tiers a doc grantee can hold, and the relation each is stored as:
//
//   editor    -> manager on the doc space
//   commenter -> writer  on the comments space
//   viewer    -> reader  on the doc space
//
// Editors get "manager" so they can share the doc themselves (pear's
// setUserRelation requires it). A commenter is granted on the comments
// space alone, and reads the doc because the comments space's writers are
// readers of the doc space.
const ROLE_TO_GRANT: Record<
  DocRole,
  { relation: "manager" | "writer" | "reader"; onComments: boolean }
> = {
  editor: { relation: "manager", onComments: false },
  commenter: { relation: "writer", onComments: true },
  viewer: { relation: "reader", onComments: false },
};

// grantSpaces returns the two spaces a doc's grants can live on: its own
// and its comments space.
function grantSpaces(docId: SpaceRefString) {
  const commentsSpace = commentsSpaceUri(docId);
  return [
    { space: docId, onComments: false },
    ...(commentsSpace ? [{ space: commentsSpace, onComments: true }] : []),
  ];
}

// relationToRole maps a stored relation back to the tier it represents; the
// space it was found on is part of the answer.
function relationToRole(
  relation: string,
  onComments: boolean,
): DocRole | undefined {
  if (onComments) return relation === "writer" ? "commenter" : undefined;
  if (relation === "manager" || relation === "writer") return "editor";
  if (relation === "reader") return "viewer";
  return undefined;
}

function canComment(role: DocRole | null): boolean {
  return role === "editor" || role === "commenter";
}

// roleOn resolves the member's tier on a doc.
const roleOn = docRole;

// requireDocInGroup checks the doc belongs to the group the page is in, so
// a group's pages can't be pointed at another group's doc.
const requireDocInGroup = Effect.fn("docs.requireDocInGroup")(function* (
  org: string,
  docId: string,
) {
  const db = yield* Database;
  const doc = yield* Effect.promise(() => docByUri(db, docId));
  if (doc && doc.ownerDid !== org) {
    return yield* new BadRequest({
      message: "That doc belongs to another group",
    });
  }
  return doc;
});

// DocView is a listed doc with its creator's name, for the file explorer.
// creatorName is null when the doc has no recorded creator (one created
// before docs recorded it) or the creator has no profile name.
export interface DocView extends DocSummary {
  creatorName: string | null;
}

// listDocs returns the docs the member can open in the group, with who
// created each, resolved the same way as an upload's uploader.
export const listDocs = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("docs.list", ({ did, org }) =>
      Effect.gen(function* () {
        const db = yield* Database;
        const rows = yield* Effect.promise(() => docsFor(db, did, org));
        const creators = rows.flatMap((r) =>
          r.createdBy ? [r.createdBy] : [],
        );
        const profiles = yield* getProfiles(did, creators, org);
        return rows.map((r): DocView => {
          const p = r.createdBy ? profiles.get(r.createdBy) : undefined;
          return { ...r, creatorName: p?.displayName || p?.handle || null };
        });
      }),
    ),
  );

// createDoc creates a doc in the group: its space (owned by the group), a
// record of who created it, a manager grant for its creator, its comments
// space, and the local rows that make it show up in the creator's list
// before the syncer catches up.
export const createDoc = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("docs.create", ({ did, org }) =>
      Effect.gen(function* () {
        // Sharing an org doc goes through the group's own session.
        yield* requireConnected(org);
        const xrpc = yield* Xrpc;
        const group = (yield* Xrpc).asGroup(org).atHost;
        const env = yield* AppEnv;
        const db = yield* Database;
        const ownerDid = org;

        const uri = yield* createDocSpace(org);
        yield* Effect.annotateCurrentSpan({ doc: uri });

        // An org doc space is created with no roles, so its creator holds
        // nothing on it yet. The group owns the space, so its
        // session can grant them manager.
        yield* group.call(relationship.setUserRelation.main, {
          body: { subject: did, relation: "manager", space: uri },
        });

        // The group writes every record in the doc's space, so the space
        // itself can't say which member created it: the info record does.
        const createdAt = currentDatetimeString();
        yield* spaceRecords(xrpc.asGroup(org)).put(
          network.habitat.docs.info.main,
          { space: uri, rkey: "self" },
          { createdBy: did, createdAt },
        );

        // The comments space exists from the start, so the doc can be
        // shared with commenters right away.
        yield* ensureCommentsSpace(uri, ownerDid);
        yield* Effect.promise(async () => {
          await upsertDoc(db, {
            spaceUri: uri,
            docId: uri,
            ownerDid,
            title: "Untitled",
            createdBy: did,
            createdAt: Date.parse(createdAt),
          });
          await upsertDocAccess(db, {
            uri,
            spaceUri: uri,
            subjectDid: did,
            relation: "manager",
          });
          // Record the room's identity now, so the owner-republish alarm
          // knows the owner before the syncer delivers it.
          await env.DOC.get(env.DOC.idFromName(uri)).seedIdentity({
            spaceUri: uri,
            ownerDid,
          });
        });
        yield* Effect.logInfo("created doc", { doc: uri });
        return { docId: uri, uri };
      }),
    ),
  );

export const getDocRole = createServerFn({ method: "GET" })
  .validator(orgInput(DocFields))
  .handler(
    orgFn("docs.role", ({ did }, data) =>
      Effect.gen(function* () {
        return yield* roleOn(did, data.docId);
      }),
    ),
  );

// getDocInitialState returns the doc's current Yjs state so the editor
// renders with content before its WebSocket connects. DocRoom itself has no
// ACL, so this checks the member's tier first.
export const getDocInitialState = createServerFn({ method: "GET" })
  .validator(orgInput(DocFields))
  .handler(
    orgFn("docs.initialState", ({ did, org }, data) =>
      Effect.gen(function* () {
        yield* requireDocInGroup(org, data.docId);
        if (!(yield* roleOn(did, data.docId))) {
          return yield* new Forbidden({
            message: "You don't have access to this doc",
          });
        }
        const env = yield* AppEnv;
        return yield* Effect.promise(() =>
          env.DOC.get(env.DOC.idFromName(data.docId)).snapshot(),
        );
      }),
    ),
  );

export const getDocSummary = createServerFn({ method: "GET" })
  .validator(orgInput(DocFields))
  .handler(
    orgFn("docs.summary", ({ org }, { docId }) =>
      requireDocInGroup(org, docId).pipe(Effect.map((doc) => doc ?? null)),
    ),
  );

// listDocAccess lists every user with a direct grant on the doc and the
// tier it gives them, read with the group's session (the group owns the
// doc, so it can always list them).
export const listDocAccess = createServerFn({ method: "GET" })
  .validator(orgInput(SharedDocFields))
  .handler(
    orgFn("docs.listAccess", ({ org }, data) =>
      Effect.gen(function* () {
        yield* requireDocInGroup(org, data.docId);
        const perSpace = yield* Effect.forEach(
          grantSpaces(data.docId),
          ({ space, onComments }) =>
            listUserGrants(org, space).pipe(
              Effect.map((relations) =>
                relations.flatMap((r) => {
                  const role = relationToRole(r.relation, onComments);
                  return role ? [{ did: r.subject, role }] : [];
                }),
              ),
            ),
          { concurrency: "unbounded" },
        );
        return perSpace.flat();
      }),
    ),
  );

const ShareFields = {
  ...SharedDocFields,
  subjectDid: Did,
  role: Schema.Literals(["editor", "commenter", "viewer"]),
};

// shareDoc grants a user a tier on the doc, replacing whatever tier they
// held before (which may live on the other of the doc's two spaces).
export const shareDoc = createServerFn({ method: "POST" })
  .validator(orgInput(ShareFields))
  .handler(
    orgFn("docs.share", ({ did, org }, data) =>
      Effect.gen(function* () {
        yield* requireDocInGroup(org, data.docId);
        const role = (yield* roleOn(did, data.docId)) ?? null;
        if (role !== "editor") {
          return yield* new Forbidden({
            message: "Only editors can share this doc",
          });
        }
        const group = (yield* Xrpc).asGroup(org).atHost;
        const db = yield* Database;
        const { relation, onComments } = ROLE_TO_GRANT[data.role];
        const spaces = grantSpaces(data.docId);
        const space = spaces.find((s) => s.onComments === onComments)?.space;
        if (!space) return yield* new BadRequest({ message: "Invalid doc" });

        if (onComments) yield* ensureCommentsSpace(data.docId, org);
        const { uri } = yield* group.call(relationship.setUserRelation.main, {
          body: { subject: data.subjectDid, relation, space },
        });
        // Clear the grant on the other space, written after the new one so
        // the subject is never briefly without access.
        const stale = spaces.find((s) => s.space !== space);
        const staleUri = stale
          ? yield* deleteUserGrant(org, stale.space, data.subjectDid)
          : undefined;
        // Update the mirror now rather than waiting on the syncer, so the
        // doc shows up in the subject's list right away.
        yield* Effect.promise(async () => {
          if (staleUri) await deleteDocAccess(db, staleUri);
          await upsertDocAccess(db, {
            uri,
            spaceUri: data.docId,
            subjectDid: data.subjectDid,
            relation,
          });
        });
        yield* Effect.logInfo("shared doc", {
          doc: data.docId,
          subject: data.subjectDid,
          role: data.role,
        });
      }),
    ),
  );

export const revokeDocAccess = createServerFn({ method: "POST" })
  .validator(orgInput({ ...SharedDocFields, subjectDid: Did }))
  .handler(
    orgFn("docs.revoke", ({ did, org }, data) =>
      Effect.gen(function* () {
        yield* requireDocInGroup(org, data.docId);
        if ((yield* roleOn(did, data.docId)) !== "editor") {
          return yield* new Forbidden({
            message: "Only editors can change who has access",
          });
        }
        const db = yield* Database;
        // Sweep both spaces: leaving a stale grant on either would keep
        // access alive.
        for (const { space } of grantSpaces(data.docId)) {
          const uri = yield* deleteUserGrant(org, space, data.subjectDid);
          if (uri) yield* Effect.promise(() => deleteDocAccess(db, uri));
        }
      }),
    ),
  );

// --- Sharing with the whole group ----------------------------------------

// The group-wide grant is "reader"/"writer", never "manager": letting every
// member reshare would be too broad.
const ORG_ROLE_TO_RELATION: Record<"editor" | "viewer", "writer" | "reader"> = {
  editor: "writer",
  viewer: "reader",
};

// groupRelation finds the doc's spaceRelation naming the group's members
// space, the record behind "share with everyone in the group".
const groupRelation = Effect.fn("docs.groupRelation")(function* (
  org: DidString,
  docId: SpaceRefString,
) {
  const group = (yield* Xrpc).asGroup(org).atHost;
  const { relations } = yield* group.call(relationship.listRelations.main, {
    params: { space: docId, subjectType: "space" },
  });
  const members = groupMembersSpace(org);
  return relations
    .filter((r) => relationship.listRelations.spaceRelationView.isTypeOf(r))
    .find((r) => r.subject === members);
});

export const getDocOrgAccess = createServerFn({ method: "GET" })
  .validator(orgInput(SharedDocFields))
  .handler(
    orgFn("docs.groupAccess", ({ org }, data) =>
      Effect.gen(function* () {
        const relation = yield* groupRelation(org, data.docId);
        if (!relation) return null;
        return relation.relation === "writer"
          ? ("editor" as const)
          : ("viewer" as const);
      }),
    ),
  );

export const shareDocWithOrg = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      ...SharedDocFields,
      role: Schema.Literals(["editor", "viewer"]),
    }),
  )
  .handler(
    orgFn("docs.shareWithGroup", ({ did, org }, data) =>
      Effect.gen(function* () {
        yield* requireDocInGroup(org, data.docId);
        if ((yield* roleOn(did, data.docId)) !== "editor") {
          return yield* new Forbidden({
            message: "Only editors can share this doc",
          });
        }
        const group = (yield* Xrpc).asGroup(org).atHost;
        const db = yield* Database;
        const { uri } = yield* group.call(relationship.setSpaceRelation.main, {
          body: {
            subject: groupMembersSpace(org),
            subjectRole: "reader",
            relation: ORG_ROLE_TO_RELATION[data.role],
            space: data.docId,
          },
        });
        yield* Effect.promise(() =>
          upsertDocOrgAccess(db, {
            uri,
            spaceUri: data.docId,
            orgDid: org,
            relation: ORG_ROLE_TO_RELATION[data.role],
          }),
        );
      }),
    ),
  );

export const revokeDocOrgAccess = createServerFn({ method: "POST" })
  .validator(orgInput(SharedDocFields))
  .handler(
    orgFn("docs.unshareWithGroup", ({ did, org }, data) =>
      Effect.gen(function* () {
        if ((yield* roleOn(did, data.docId)) !== "editor") {
          return yield* new Forbidden({
            message: "Only editors can change who has access",
          });
        }
        const relation = yield* groupRelation(org, data.docId);
        if (!relation) return;
        const group = (yield* Xrpc).asGroup(org).atHost;
        const db = yield* Database;
        yield* group.call(relationship.deleteRelation.main, {
          body: { uri: relation.uri },
        });
        yield* Effect.promise(() => deleteDocOrgAccess(db, relation.uri));
      }),
    ),
  );

// --- Comments ------------------------------------------------------------

export interface CommentsPayload {
  comments: CommentView[];
}

// listComments returns a doc's threads from the D1 mirror, each root
// comment with its replies nested on it. A reply whose root is gone has no
// anchor to show against and is left out.
export const listComments = createServerFn({ method: "GET" })
  .validator(orgInput(DocFields))
  .handler(
    orgFn("docs.listComments", ({ did }, data) =>
      Effect.gen(function* () {
        if (!(yield* roleOn(did, data.docId))) {
          return { comments: [] } satisfies CommentsPayload;
        }
        const db = yield* Database;
        const [comments, replies] = yield* Effect.promise(() =>
          Promise.all([
            commentsForDoc(db, data.docId),
            repliesForDoc(db, data.docId),
          ]),
        );
        const repliesByRoot = new Map<string, CommentReplyView[]>();
        for (const reply of replies) {
          const forRoot = repliesByRoot.get(reply.commentUri) ?? [];
          forRoot.push(toCommentReplyView(reply));
          repliesByRoot.set(reply.commentUri, forRoot);
        }
        return {
          comments: comments.map((c) =>
            toCommentView(c, { replies: repliesByRoot.get(c.uri) ?? [] }),
          ),
        } satisfies CommentsPayload;
      }),
    ),
  );

const requireCommenter = Effect.fn("docs.requireCommenter")(function* (
  did: DidString,
  docId: string,
) {
  if (!canComment(yield* roleOn(did, docId))) {
    return yield* new Forbidden({ message: "You can't comment on this doc" });
  }
});

// createComment starts a thread. anchorStart/anchorEnd are Yjs relative
// positions the client computed from its live Y.Doc.
export const createComment = createServerFn({ method: "POST" })
  .validator(
    (input: {
      org: string;
      docId: string;
      body: string;
      anchorStart: Uint8Array;
      anchorEnd: Uint8Array;
      quotedText?: string;
    }) => input,
  )
  .handler(
    orgFn("docs.createComment", ({ did, org }, data) =>
      Effect.gen(function* () {
        yield* requireCommenter(did, data.docId);
        const db = yield* Database;
        const doc = yield* Effect.promise(() => docByUri(db, data.docId));
        return yield* writeComment(did, data.docId, {
          body: data.body,
          anchorStart: data.anchorStart,
          anchorEnd: data.anchorEnd,
          quotedText: data.quotedText,
          ownerDid: doc && isValidDid(doc.ownerDid) ? doc.ownerDid : org,
        });
      }),
    ),
  );

export const createReply = createServerFn({ method: "POST" })
  .validator(
    (input: { org: string; docId: string; comment: StrongRef; body: string }) =>
      input,
  )
  .handler(
    orgFn("docs.createReply", ({ did }, data) =>
      Effect.gen(function* () {
        yield* requireCommenter(did, data.docId);
        return yield* writeReply(did, data.docId, {
          comment: data.comment,
          body: data.body,
        });
      }),
    ),
  );

const RecordFields = {
  docId: Schema.String,
  uri: Schema.String,
};

// Deleting a comment or reply: removeComment/removeReply enforce that only
// its author can.
export const deleteComment = createServerFn({ method: "POST" })
  .validator(orgInput(RecordFields))
  .handler(({ data }) =>
    runEffect(
      "docs.deleteComment",
      Effect.gen(function* () {
        yield* removeComment(yield* currentMember, data.uri);
      }),
    ),
  );

export const deleteReply = createServerFn({ method: "POST" })
  .validator(orgInput(RecordFields))
  .handler(({ data }) =>
    runEffect(
      "docs.deleteReply",
      Effect.gen(function* () {
        yield* removeReply(yield* currentMember, data.uri);
      }),
    ),
  );

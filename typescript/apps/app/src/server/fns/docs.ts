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
import {
  type Access,
  holds,
  MANAGE,
  READ,
  WRITE,
  writesWithoutManaging,
} from "@/server/docs/access";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import { AppEnv, currentMember, query } from "@/server/effect/services";
import { requireConnected } from "@/server/group/connection";
import { getProfiles } from "@/server/group/profile";
import * as atgrp from "internal/atgrp";
import { atHost } from "@/server/xrpc/atgrpHosts";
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

// The tiers a doc grantee can hold, and the access each is granted:
//
//   editor    -> MANAGE on the doc space
//   commenter -> WRITE  on the comments space
//   viewer    -> READ   on the doc space
//
// Editors get manage:update so they can share the doc themselves (pear's
// setUserRelation requires it). A commenter is granted on the comments
// space alone, and reads the doc because the comments space's writers are
// readers of the doc space.
const ROLE_TO_GRANT: Record<
  DocRole,
  { access: Access[]; onComments: boolean }
> = {
  editor: { access: MANAGE, onComments: false },
  commenter: { access: WRITE, onComments: true },
  viewer: { access: READ, onComments: false },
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

// relationToRole maps a stored relation's access back to the tier it
// represents; the space it was found on is part of the answer. The owner's
// own relation is no tier.
function relationToRole(
  access: readonly string[],
  onComments: boolean,
): DocRole | undefined {
  if (onComments)
    return writesWithoutManaging(access) ? "commenter" : undefined;
  if (access.includes(holds.own)) return undefined;
  if (access.includes(holds.write)) return "editor";
  if (access.includes(holds.read)) return "viewer";
  return undefined;
}

function canComment(role: DocRole | null): boolean {
  return role === "editor" || role === "commenter";
}

// roleOn resolves the member's tier on a doc.
const roleOn = docRole;

// requireDocInGroup checks the doc belongs to the group the page is in, so
// a group's pages can't be pointed at another group's doc.
const requireDocInGroup = Effect.fn("requireDocInGroup")(function* (
  org: string,
  docId: string,
) {
  const doc = yield* query((db) => docByUri(db, docId));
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
    orgFn("docs.list", function* ({ did, org }) {
      const rows = yield* query((db) => docsFor(db, did, org));
      const creators = rows.flatMap((r) => (r.createdBy ? [r.createdBy] : []));
      const profiles = yield* getProfiles(did, creators, org);
      return rows.map((r): DocView => {
        const p = r.createdBy ? profiles.get(r.createdBy) : undefined;
        return { ...r, creatorName: p?.displayName || p?.handle || null };
      });
    }),
  );

// createDoc creates a doc in the group: its space (owned by the group), a
// record of who created it, a manager grant for its creator, its comments
// space, and the local rows that make it show up in the creator's list
// before the syncer catches up.
export const createDoc = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("docs.create", function* ({ did, org }) {
      // Sharing an org doc goes through the group's own session.
      yield* requireConnected(org);
      const xrpc = yield* Xrpc;
      const group = yield* atHost((yield* Xrpc).asGroup(org), org);
      const env = yield* AppEnv;
      const ownerDid = org;

      const uri = yield* createDocSpace(org);
      yield* Effect.annotateCurrentSpan({ doc: uri });

      // An org doc space is created with no roles, so its creator holds
      // nothing on it yet. The group owns the space, so its
      // session can grant them manage access.
      yield* group.call(relationship.setUserRelation.main, {
        body: { subject: did, access: MANAGE, space: uri },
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
      yield* query(async (db) => {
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
          access: MANAGE,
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
  );

export const getDocRole = createServerFn({ method: "GET" })
  .validator(orgInput(DocFields))
  .handler(
    orgFn("docs.role", function* ({ did }, data) {
      return yield* roleOn(did, data.docId);
    }),
  );

// getDocInitialState returns the doc's current Yjs state so the editor
// renders with content before its WebSocket connects. DocRoom itself has no
// ACL, so this checks the member's tier first.
export const getDocInitialState = createServerFn({ method: "GET" })
  .validator(orgInput(DocFields))
  .handler(
    orgFn("docs.initialState", function* ({ did, org }, data) {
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
  );

export const getDocSummary = createServerFn({ method: "GET" })
  .validator(orgInput(DocFields))
  .handler(
    orgFn("docs.summary", function* ({ org }, { docId }) {
      return yield* requireDocInGroup(org, docId).pipe(
        Effect.map((doc) => doc ?? null),
      );
    }),
  );

// listDocAccess lists every user with a direct grant on the doc and the
// tier it gives them, read with the group's session (the group owns the
// doc, so it can always list them).
export const listDocAccess = createServerFn({ method: "GET" })
  .validator(orgInput(SharedDocFields))
  .handler(
    orgFn("docs.listAccess", function* ({ org }, data) {
      yield* requireDocInGroup(org, data.docId);
      const perSpace = yield* Effect.forEach(
        grantSpaces(data.docId),
        ({ space, onComments }) =>
          listUserGrants(org, space).pipe(
            Effect.map((relations) =>
              relations.flatMap((r) => {
                const role = relationToRole(r.access, onComments);
                return role ? [{ did: r.subject, role }] : [];
              }),
            ),
          ),
        { concurrency: "unbounded" },
      );
      return perSpace.flat();
    }),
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
    orgFn("docs.share", function* ({ did, org }, data) {
      yield* requireDocInGroup(org, data.docId);
      const role = (yield* roleOn(did, data.docId)) ?? null;
      if (role !== "editor") {
        return yield* new Forbidden({
          message: "Only editors can share this doc",
        });
      }
      const group = yield* atHost((yield* Xrpc).asGroup(org), org);
      const { access, onComments } = ROLE_TO_GRANT[data.role];
      const spaces = grantSpaces(data.docId);
      const space = spaces.find((s) => s.onComments === onComments)?.space;
      if (!space) return yield* new BadRequest({ message: "Invalid doc" });

      if (onComments) yield* ensureCommentsSpace(data.docId, org);
      const { uri } = yield* group.call(relationship.setUserRelation.main, {
        body: { subject: data.subjectDid, access, space },
      });
      // Clear the grant on the other space, written after the new one so
      // the subject is never briefly without access.
      const stale = spaces.find((s) => s.space !== space);
      const staleUri = stale
        ? yield* deleteUserGrant(org, stale.space, data.subjectDid)
        : undefined;
      // Update the mirror now rather than waiting on the syncer, so the
      // doc shows up in the subject's list right away.
      yield* query(async (db) => {
        if (staleUri) await deleteDocAccess(db, staleUri);
        await upsertDocAccess(db, {
          uri,
          spaceUri: data.docId,
          subjectDid: data.subjectDid,
          access,
        });
      });
      yield* Effect.logInfo("shared doc", {
        doc: data.docId,
        subject: data.subjectDid,
        role: data.role,
      });
    }),
  );

export const revokeDocAccess = createServerFn({ method: "POST" })
  .validator(orgInput({ ...SharedDocFields, subjectDid: Did }))
  .handler(
    orgFn("docs.revoke", function* ({ did, org }, data) {
      yield* requireDocInGroup(org, data.docId);
      if ((yield* roleOn(did, data.docId)) !== "editor") {
        return yield* new Forbidden({
          message: "Only editors can change who has access",
        });
      }
      // Sweep both spaces: leaving a stale grant on either would keep
      // access alive.
      for (const { space } of grantSpaces(data.docId)) {
        const uri = yield* deleteUserGrant(org, space, data.subjectDid);
        if (uri) yield* query((db) => deleteDocAccess(db, uri));
      }
    }),
  );

// --- Sharing with the whole group ----------------------------------------

// The group-wide grant is READ or WRITE, never MANAGE: letting every member
// reshare would be too broad.
const ORG_ROLE_TO_ACCESS: Record<"editor" | "viewer", Access[]> = {
  editor: WRITE,
  viewer: READ,
};

// groupRelation finds the doc's spaceRelation naming the group's members
// space, the record behind "share with everyone in the group".
const groupRelation = Effect.fn("groupRelation")(function* (
  org: DidString,
  docId: SpaceRefString,
) {
  const group = yield* atHost((yield* Xrpc).asGroup(org), org);
  const { relations } = yield* group.call(relationship.listRelations.main, {
    params: { space: docId, subjectType: "space" },
  });
  const members = atgrp.membersSpace(org);
  return relations
    .filter((r) => relationship.listRelations.spaceRelationView.isTypeOf(r))
    .find((r) => r.subject === members);
});

export const getDocOrgAccess = createServerFn({ method: "GET" })
  .validator(orgInput(SharedDocFields))
  .handler(
    orgFn("docs.groupAccess", function* ({ org }, data) {
      const relation = yield* groupRelation(org, data.docId);
      if (!relation) return null;
      return relation.access.includes(holds.write)
        ? ("editor" as const)
        : ("viewer" as const);
    }),
  );

export const shareDocWithOrg = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      ...SharedDocFields,
      role: Schema.Literals(["editor", "viewer"]),
    }),
  )
  .handler(
    orgFn("docs.shareWithGroup", function* ({ did, org }, data) {
      yield* requireDocInGroup(org, data.docId);
      if ((yield* roleOn(did, data.docId)) !== "editor") {
        return yield* new Forbidden({
          message: "Only editors can share this doc",
        });
      }
      const group = yield* atHost((yield* Xrpc).asGroup(org), org);
      const { uri } = yield* group.call(relationship.setSpaceRelation.main, {
        body: {
          subject: atgrp.membersSpace(org),
          subjectAccess: holds.read,
          access: ORG_ROLE_TO_ACCESS[data.role],
          space: data.docId,
        },
      });
      yield* query((db) =>
        upsertDocOrgAccess(db, {
          uri,
          spaceUri: data.docId,
          orgDid: org,
          access: ORG_ROLE_TO_ACCESS[data.role],
        }),
      );
    }),
  );

export const revokeDocOrgAccess = createServerFn({ method: "POST" })
  .validator(orgInput(SharedDocFields))
  .handler(
    orgFn("docs.unshareWithGroup", function* ({ did, org }, data) {
      if ((yield* roleOn(did, data.docId)) !== "editor") {
        return yield* new Forbidden({
          message: "Only editors can change who has access",
        });
      }
      const relation = yield* groupRelation(org, data.docId);
      if (!relation) return;
      const group = yield* atHost((yield* Xrpc).asGroup(org), org);
      yield* group.call(relationship.deleteRelation.main, {
        body: { uri: relation.uri },
      });
      yield* query((db) => deleteDocOrgAccess(db, relation.uri));
    }),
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
    orgFn("docs.listComments", function* ({ did }, data) {
      if (!(yield* roleOn(did, data.docId))) {
        return { comments: [] } satisfies CommentsPayload;
      }
      const [comments, replies] = yield* query((db) =>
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
  );

const requireCommenter = Effect.fn("requireCommenter")(function* (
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
    orgFn("docs.createComment", function* ({ did, org }, data) {
      yield* requireCommenter(did, data.docId);
      const doc = yield* query((db) => docByUri(db, data.docId));
      return yield* writeComment(did, data.docId, {
        body: data.body,
        anchorStart: data.anchorStart,
        anchorEnd: data.anchorEnd,
        quotedText: data.quotedText,
        ownerDid: doc && isValidDid(doc.ownerDid) ? doc.ownerDid : org,
      });
    }),
  );

export const createReply = createServerFn({ method: "POST" })
  .validator(
    (input: { org: string; docId: string; comment: StrongRef; body: string }) =>
      input,
  )
  .handler(
    orgFn("docs.createReply", function* ({ did }, data) {
      yield* requireCommenter(did, data.docId);
      return yield* writeReply(did, data.docId, {
        comment: data.comment,
        body: data.body,
      });
    }),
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

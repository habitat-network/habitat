import {
  AtUri,
  currentDatetimeString,
  SpaceRef,
  type DidString,
  type SpaceRefString,
} from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import {
  deleteComment,
  deleteCommentReply,
  upsertComment,
  upsertCommentReply,
  type CommentReplyRow,
  type CommentRow,
  type Db,
} from "@/db";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import { Database } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";
import { createSpace, spaceRecords, unless } from "@/server/xrpc/records";
import {
  DOCS_SPACE_TYPE,
  groupAtHost,
  RELATION_SPACE_POLICY,
} from "./docs.server";

// memberRecords is the member's own repo: their comments and replies.
const memberRecords = (did: DidString) =>
  Xrpc.useSync((xrpc) => spaceRecords(xrpc.asUser(did)));

// Server-only comment helpers. Only createServerFn-wrapped exports may be
// statically imported from client-reachable code, so these live apart from
// ../fns/docs.ts.

// COMMENTS_SPACE_TYPE is the space type of a doc's companion comments
// space. Comments deliberately don't live in the doc space itself: a doc
// space's writers are the people who may change the document's own text,
// and we want the two governed as one permission structure without
// conflating them — a comment record landing in the doc space would be
// indistinguishable, to anything reading the space, from document state.
export const COMMENTS_SPACE_TYPE = "network.habitat.docs.comments";
const { comment, commentReply } = network.habitat.docs;
export const COMMENT_COLLECTION = comment.$nsid;
export const COMMENT_REPLY_COLLECTION = commentReply.$nsid;

// A StrongRef is com.atproto.repo.strongRef's shape: a URI pinned to the
// exact record version (by CID) it refers to. Replies reference a thread's
// root comment this way rather than by a client-chosen thread id, per the
// AT Protocol style guide's guidance on referencing another record.
export interface StrongRef {
  uri: string;
  cid: string;
}

// commentsSpaceUri derives the URI of a doc's comments space from the doc's
// own space URI: same owner, same space key, comments space type. Deriving
// it rather than storing it means any chalk instance holding a docId can
// name the comments space without a lookup — the same reason docId is the
// doc's full space URI in the first place (see createDoc). Returns
// undefined if docId isn't a well-formed space URI.
export function commentsSpaceUri(docId: string): SpaceRefString | undefined {
  const parts = parseSpaceRef(docId);
  if (!parts) return undefined;
  return new SpaceRef(
    parts.spaceDid,
    COMMENTS_SPACE_TYPE,
    parts.skey,
  ).toString();
}

// parseSpaceRef parses a space URI, returning undefined (rather than
// throwing, like SpaceRef.parse) if it's malformed.
function parseSpaceRef(uri: string): SpaceRef | undefined {
  try {
    return SpaceRef.parse(uri);
  } catch {
    return undefined;
  }
}

// SpaceRole is the vocabulary network.habitat.relationship uses for the
// roles a spaceRelation can grant or draw from.
type SpaceRole = "reader" | "writer" | "manager";

// SPACE_RELATIONS is the inheritance a doc and its comments space are
// wired together with. Each entry reads "everyone holding subjectRole on
// the subject space holds relation on the target space", and `reversed`
// says which of the two spaces is the subject: false is doc → comments,
// true is comments → doc. A spaceRelation is a live userset, not a
// snapshot of who held the role when it was written, so none of this
// needs re-syncing as people are added and removed.
//
// The first two make sharing the doc share its comments: its readers can
// read them, its writers can write them, and revoking doc access revokes
// comment access with it.
//
// The third is what a commenter *is* — someone granted writer on the
// comments space directly, who thereby reads the doc without a second
// grant on the doc space to keep in sync (see shareDoc). It runs the
// other way round, which is why the subject/target can't be implied.
//
// The fourth lets any doc editor add commenters: setUserRelation requires
// manager on the space being granted on, and without this only the
// comments space's creator (the doc owner) would hold that — even though
// the same editor can already add editors and viewers to the doc itself.
const SPACE_RELATIONS: {
  subjectRole: SpaceRole;
  relation: SpaceRole;
  reversed?: boolean;
}[] = [
  { subjectRole: "reader", relation: "reader" },
  { subjectRole: "writer", relation: "writer" },
  { subjectRole: "writer", relation: "reader", reversed: true },
  { subjectRole: "manager", relation: "manager" },
];

// ensureCommentsSpace creates a doc's comments space and its inheritance
// from the doc space, and is safe to call repeatedly: creating a space that
// already exists fails with SpaceAlreadyExists, and re-setting a relation
// that already exists is a no-op write (setSpaceRelation is an upsert on
// the same subject/role pair). Those expected outcomes are swallowed,
// because every caller's real question is "is the space there now", not
// "did this call create it". Anything else is logged: it doesn't stop the
// caller (the putRecord/listRecords that follows is the real gate) but it
// is the only place the reason is visible, and a comments space that was
// never created surfaces downstream as an opaque SpaceNotFound.
//
// Both calls are made as the *doc owner*, not as the signed-in member.
// createSpace anchors the space on the caller's own DID, and
// setSpaceRelation requires manager on the comments space, which only its
// owner has — so a non-owner being the first to comment on a doc shared
// with them would otherwise fail both steps and leave them unable to
// comment at all. A group's doc is owned by the group, so its comments space
// is created with the group's own session.
export const ensureCommentsSpace = Effect.fn("docs.ensureCommentsSpace")(
  function* (docId: string, ownerDid: DidString) {
    const doc = parseSpaceRef(docId);
    const spaceUri = commentsSpaceUri(docId);
    if (!doc || !spaceUri) return undefined;
    const xrpc = yield* Xrpc;
    const group = yield* groupAtHost(ownerDid);

    // Already exists is the common case on every call after the first.
    yield* createSpace(
      xrpc.asGroup(ownerDid),
      COMMENTS_SPACE_TYPE,
      RELATION_SPACE_POLICY,
      doc.skey,
    ).pipe(
      Effect.asVoid,
      unless("SpaceAlreadyExists"),
      Effect.catch((error) =>
        Effect.logError("creating comments space failed", {
          space: spaceUri,
          error,
        }),
      ),
    );

    // A no-op re-set doesn't fail, so anything here is a real failure: the
    // space wasn't created above, or the owner session is missing. The
    // read/write that follows is still the real gate.
    yield* Effect.forEach(
      SPACE_RELATIONS,
      ({ subjectRole, relation, reversed }) => {
        const [subject, space] = reversed
          ? [spaceUri, doc.toString()]
          : [doc.toString(), spaceUri];
        return group
          .call(network.habitat.relationship.setSpaceRelation.main, {
            body: { subject, subjectRole, relation, space },
          })
          .pipe(
            Effect.catch((error) =>
              Effect.logError("setting comments space relation failed", {
                subject,
                subjectRole,
                space,
                relation,
                error,
              }),
            ),
          );
      },
      { discard: true },
    );

    // No watch needed: the group's stream carries every space the group
    // owns, this one included, from the moment it exists.
    return spaceUri;
  },
);

// docSpaceUriForComments is commentsSpaceUri's inverse: given a comments
// space's URI, the doc space it belongs to. Used by the sync sink,
// which sees comment records addressed by the comments space and has to
// file them under the doc the rest of chalk keys everything by.
export function docSpaceUriForComments(
  commentsSpace: string,
): string | undefined {
  const parts = parseSpaceRef(commentsSpace);
  if (!parts || parts.spaceType !== COMMENTS_SPACE_TYPE) return undefined;
  return new SpaceRef(parts.spaceDid, DOCS_SPACE_TYPE, parts.skey).toString();
}

// parseCommentsRecordUri splits a record URI living in a doc's comments
// space into the parts a putRecord/deleteRecord on it needs (its space,
// the repo holding it, and its rkey), rejecting anything that isn't a
// record of the expected collection in a comments space — so a caller
// can't be tricked into rewriting an unrelated record by passing its URI
// to a comment mutation. The rkey comes back this way rather than being
// chosen by chalk: these records are keyed "tid" and pear mints one itself
// when putRecord is called without an rkey (see internal/spaces/store.go's
// PutRecord), so the URI it returns is the only place the key exists.
export function parseCommentsRecordUri(
  uri: string,
  collection: string,
):
  | {
      spaceUri: SpaceRefString;
      docSpaceUri: string;
      repo: string;
      rkey: string;
    }
  | undefined {
  let atUri: AtUri;
  try {
    atUri = new AtUri(uri);
  } catch {
    return undefined;
  }
  const spaceRef = atUri.isSpace ? SpaceRef.for(atUri.href) : undefined;
  const { authorDid, rkey } = atUri;
  if (!spaceRef || spaceRef.spaceType !== COMMENTS_SPACE_TYPE) return undefined;
  if (atUri.collection !== collection || !authorDid || !rkey) return undefined;
  const spaceUri = spaceRef.toString();
  const docSpaceUri = docSpaceUriForComments(spaceUri);
  if (!docSpaceUri) return undefined;
  return { spaceUri, docSpaceUri, repo: authorDid, rkey };
}

// parseCommentRecordUri is parseCommentsRecordUri fixed to the root
// comment collection — kept as its own name since it's the common case
// (deleting/referencing a root comment).
export function parseCommentRecordUri(uri: string) {
  return parseCommentsRecordUri(uri, COMMENT_COLLECTION);
}

export interface CommentReplyView {
  uri: string;
  commentUri: string;
  authorDid: string;
  body: string;
  createdAt: number;
}

export function toCommentReplyView(row: CommentReplyRow): CommentReplyView {
  return {
    uri: row.uri,
    commentUri: row.commentUri,
    authorDid: row.authorDid,
    body: row.body,
    createdAt: row.createdAt,
  };
}

// CommentView is the shape createComment/listComments hand back to the
// client — a CommentRow (the D1 mirror's own shape) with authorDid
// promoted from bookkeeping into what the UI actually renders, plus its
// replies nested in rather than two parallel lists the client would
// otherwise have to re-join itself. cid rides along so the client can
// build a StrongRef to this comment (to reply to it) without a second
// round-trip.
export interface CommentView {
  uri: string;
  cid: string;
  authorDid: string;
  body: string;
  anchorStart: Uint8Array;
  anchorEnd: Uint8Array;
  quotedText: string | null;
  createdAt: number;
  replies: CommentReplyView[];
}

// toCommentView needs replies passed in rather than deriving them itself:
// a single CommentRow has no way to know them — they come from the
// comment_replies table, joined up in functions.ts's listComments, which
// is the only caller with both in hand. A freshly-written comment
// (writeComment) naturally has none yet.
export function toCommentView(
  row: CommentRow,
  opts: { replies: CommentReplyView[] },
): CommentView {
  return {
    uri: row.uri,
    cid: row.cid,
    authorDid: row.authorDid,
    body: row.body,
    anchorStart: row.anchorStart,
    anchorEnd: row.anchorEnd,
    quotedText: row.quotedText,
    createdAt: row.createdAt,
    replies: opts.replies,
  };
}

// writeComment creates the doc's comments space on first use (see
// ensureCommentsSpace), writes the root comment record — including its
// CRDT anchor, computed client-side from the live Y.Doc before this is
// ever called, since only a client holding that document can derive it —
// and mirrors it into D1 immediately rather than waiting on the syncer
// to deliver the same record back. The sink's own upsertComment
// is a no-op once this has landed (same uri). Caller is responsible for
// the role check (../fns/docs.ts's createComment requires a commenter
// before calling this) — pear would reject the write anyway for a
// non-writer, but checking first turns that into a clear "forbidden"
// instead of a proxied error.
export const writeComment = Effect.fn("docs.writeComment")(function* (
  did: DidString,
  docId: string,
  opts: {
    body: string;
    anchorStart: Uint8Array;
    anchorEnd: Uint8Array;
    quotedText?: string;
    ownerDid: DidString;
  },
) {
  const spaceUri = yield* ensureCommentsSpace(docId, opts.ownerDid);
  if (!spaceUri) return yield* new BadRequest({ message: "invalid docId" });

  const createdAt = currentDatetimeString();
  // No rkey: comment records are keyed "tid" and pear mints one itself, so
  // the returned URI carries the key. The anchors' bytes go on the wire as
  // the lexicon bytes type's JSON form ({"$bytes": "<base64>"}).
  const { uri, cid } = yield* (yield* memberRecords(did)).create(
    comment.main,
    spaceUri,
    {
      body: opts.body,
      anchorStart: opts.anchorStart,
      anchorEnd: opts.anchorEnd,
      ...(opts.quotedText ? { quotedText: opts.quotedText } : {}),
      createdAt,
    },
  );

  const row: CommentRow = {
    uri,
    cid,
    docSpaceUri: docId,
    authorDid: did,
    body: opts.body,
    anchorStart: opts.anchorStart,
    anchorEnd: opts.anchorEnd,
    quotedText: opts.quotedText ?? null,
    createdAt: Date.parse(createdAt),
  };
  const db = yield* Database;
  yield* Effect.promise(() => upsertComment(db, row));
  return toCommentView(row, { replies: [] });
});

// writeReply writes a network.habitat.docs.commentReply record referencing
// the thread's root comment by strongRef (see that lexicon's comment for
// why replies don't carry their own anchor). Mirrors eagerly into D1 for
// the same reason writeComment does.
export const writeReply = Effect.fn("docs.writeReply")(function* (
  did: DidString,
  docId: string,
  opts: { comment: StrongRef; body: string },
) {
  const spaceUri = commentsSpaceUri(docId);
  if (!spaceUri) return yield* new BadRequest({ message: "invalid docId" });
  const ref = commentReply.commentRef.safeParse(opts.comment);
  if (!ref.success) {
    return yield* new BadRequest({ message: "invalid comment" });
  }

  const createdAt = currentDatetimeString();
  const { uri } = yield* (yield* memberRecords(did)).create(
    commentReply.main,
    spaceUri,
    { comment: ref.value, body: opts.body, createdAt },
  );

  const row: CommentReplyRow = {
    uri,
    docSpaceUri: docId,
    commentUri: opts.comment.uri,
    authorDid: did,
    body: opts.body,
    createdAt: Date.parse(createdAt),
  };
  const db = yield* Database;
  yield* Effect.promise(() => upsertCommentReply(db, row));
  return toCommentReplyView(row);
});

// removeRecord deletes one of did's own comment or reply records and its D1
// mirror row. Only its own author can: the record lives in their repo, and
// pear rejects a write to anyone else's — checked here first (via the uri
// itself, which is self-describing: see parseCommentsRecordUri) so a
// mismatched caller gets a clear "forbidden" rather than a proxied 403. The
// row is dropped now rather than when the synced delete arrives, for the
// same reason writeComment mirrors eagerly.
const removeRecord = (
  schema: typeof comment.main | typeof commentReply.main,
  unmirror: (db: Db, uri: string) => Promise<unknown>,
) =>
  Effect.fn(`docs.remove.${schema.$type}`)(function* (
    did: DidString,
    uri: string,
  ) {
    const parsed = parseCommentsRecordUri(uri, schema.$type);
    if (!parsed || parsed.repo !== did) {
      return yield* new Forbidden({ message: "forbidden" });
    }
    yield* (yield* memberRecords(did)).delete(schema, {
      space: parsed.spaceUri,
      rkey: parsed.rkey,
    });
    const db = yield* Database;
    yield* Effect.promise(() => unmirror(db, uri));
  });

export const removeComment = removeRecord(comment.main, deleteComment);
export const removeReply = removeRecord(commentReply.main, deleteCommentReply);

import {
  isSpaceRefString,
  type DidString,
  type SpaceRefString,
} from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import { isRefusal } from "@/server/effect/errors";
import { Xrpc } from "@/server/xrpc/client";
import { createSpace } from "@/server/xrpc/records";
import { groupHostService } from "@/server/xrpc/routes";
import { commentsSpaceUri } from "./comments.server";

// Server-only helpers for docs: creating doc spaces, resolving a member's
// tier on a doc, and listing and deleting the grants behind sharing, all
// through network.habitat.relationship.

export const DOCS_SPACE_TYPE = "network.habitat.docs";
// Space policy for every space the app creates: access is decided by the
// space's userRelation/spaceRelation records (network.habitat.relationspace).
export const RELATION_SPACE_POLICY = {
  $type: "network.habitat.relationspace.policy",
} as const;
export const CRDT_COLLECTION = "network.habitat.docs.crdt";

const relationship = network.habitat.relationship;

// groupAtHost is the group's session calling the group host: grants on a
// doc are written and listed by the group, which owns the doc's spaces.
// Every relationship call names the space, and so the group.
export const groupAtHost = Effect.fn("docs.groupAtHost")(function* (
  org: DidString,
) {
  const xrpc = yield* Xrpc;
  return xrpc.asGroup(org).proxyTo(yield* groupHostService);
});

// createDocSpace creates the underlying space for a new doc in org, as the
// group, with the session an admin connected. Access comes from the doc's
// relations: sharing with everyone names the group's members space
// (groupMembersSpace).
export const createDocSpace = Effect.fn("docs.createSpace")(function* (
  org: DidString,
) {
  const xrpc = yield* Xrpc;
  return yield* createSpace(
    xrpc.asGroup(org),
    DOCS_SPACE_TYPE,
    RELATION_SPACE_POLICY,
  );
});

// checkRelation asks pear whether did holds relation on space. A caller who
// doesn't already hold at least reader has the check endpoint reject the
// query itself (it requires reader to call) rather than answer
// { allowed: false }; both mean "no". Pear turning the check down is a 4xx
// (isRefusal), and so is a space that isn't one. Anything else (an expired
// session, pear failing) isn't an answer, so it fails the Effect for the
// caller to report rather than being shown to the member as "no access".
const checkRelation = Effect.fn("docs.checkRelation")(function* (
  did: DidString,
  space: string,
  relation: "writer" | "reader",
) {
  if (!isSpaceRefString(space)) return false;
  // Asked as the member: the check answers for the caller.
  const xrpc = yield* Xrpc;
  return yield* xrpc
    .asUser(did)
    .proxyTo(yield* groupHostService)
    .call(relationship.checkUserRelation.main, {
      params: { subject: did, relation, space },
    })
    .pipe(
      Effect.map((res) => res.allowed),
      Effect.catchTag("HabitatError", (e) =>
        isRefusal(e) ? Effect.succeed(false) : Effect.fail(e),
      ),
    );
});

// hasDocAccess is the one place the app checks network.habitat.relationship
// before handing out a doc's content: DocRoom itself has no ACL, so it would
// otherwise fan out to whoever asks.
export const hasDocAccess = (did: DidString, docId: string) =>
  checkRelation(did, docId, "reader");

// DocRole is the caller's tier on a doc: an editor can change the
// document itself, a commenter can only add comments to it, a viewer can
// only read. null is no access at all.
export type DocRole = "editor" | "commenter" | "viewer";

// docRole resolves the caller's own tier on a doc, from three live
// relation checks:
//
//   writer on the doc space      -> editor    (also true of the owner/a manager)
//   writer on the comments space -> commenter (what a commenter grant writes)
//   reader on the doc space      -> viewer
//
// The order is load-bearing, because the two spaces inherit from each
// other (see SPACE_RELATIONS): an editor is a comments-space writer too,
// and a commenter is a doc-space reader too, so a lower tier's check
// passes for everyone above it. The highest one that matches wins.
//
// The three checks are issued together rather than in sequence — one
// round-trip's latency instead of up to three, and the answer is the same
// either way.
//
// Used to decide what the client offers (an editable editor, a comment
// box, neither); it is not itself the access gate — hasDocAccess and the
// WS route's forbidden response are what actually gate the doc, and pear
// rejects a write from someone who only holds a lower role regardless of
// what the client renders.
export const docRole = Effect.fn("docs.docRole")(function* (
  did: DidString,
  docId: string,
) {
  const [isDocWriter, isCommentsWriter, isDocReader] = yield* Effect.all(
    [
      checkRelation(did, docId, "writer"),
      checkRelation(did, commentsSpaceUri(docId) ?? "", "writer"),
      checkRelation(did, docId, "reader"),
    ],
    { concurrency: "unbounded" },
  );
  const role: DocRole | null = isDocWriter
    ? "editor"
    : isCommentsWriter
      ? "commenter"
      : isDocReader
        ? "viewer"
        : null;
  return role;
});

// listUserGrants lists the user grants on space — every one, or only those
// of filter's subject or relation.
//
// A space that doesn't exist holds no grants, rather than being an error:
// docs created before comments spaces were introduced have none, and pear
// rejects any relationship query against a missing space as SpaceNotFound.
// Without this, every sharing path that also looks at a doc's comments
// space would fail outright for those docs.
export const listUserGrants = Effect.fn("docs.listUserGrants")(function* (
  org: DidString,
  space: SpaceRefString,
  filter: { subjectDid?: DidString; relation?: string } = {},
) {
  const group = yield* groupAtHost(org);
  return yield* group
    .call(relationship.listRelations.main, {
      params: { space, subjectType: "user", ...filter },
    })
    .pipe(
      Effect.map(({ relations }) =>
        relations.filter((r) =>
          relationship.listRelations.userRelationView.isTypeOf(r),
        ),
      ),
      Effect.catchTag("HabitatError", (e) =>
        e.error === "SpaceNotFound" ? Effect.succeed([]) : Effect.fail(e),
      ),
    );
});

// deleteUserGrant removes subjectDid's own grant record on space, if they
// hold one, returning the deleted record's URI so the caller can drop the
// matching doc_access row without waiting on the synced delete.
//
// deleteRelation takes the relation record's own URI rather than a
// (did, space) pair, so the URI has to be looked up first — no separate
// index of grant URIs is kept anywhere.
//
// Used both to revoke access outright and, when re-sharing, to clear the
// grant a subject holds on the *other* of a doc's two spaces: a role
// change within one space overwrites in place (pear's SetUserRelation
// keys the record by subject DID and drops the other role's tuples), but
// commenter lives on the comments space while editor and viewer live on
// the doc space, so changing across that line would otherwise leave the
// old grant standing alongside the new one.
export const deleteUserGrant = Effect.fn("docs.deleteUserGrant")(function* (
  org: DidString,
  space: SpaceRefString,
  subjectDid: DidString,
) {
  const [relation] = yield* listUserGrants(org, space, { subjectDid });
  if (!relation) return undefined;
  const group = yield* groupAtHost(org);
  yield* group.call(relationship.deleteRelation.main, {
    body: { uri: relation.uri },
  });
  return relation.uri;
});

import { DurableObject } from "cloudflare:workers";
import { isSpaceRefString, isValidDid, SpaceRef } from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import * as Y from "yjs";
import * as encoding from "lib0/encoding";
import * as decoding from "lib0/decoding";
import * as syncProtocol from "y-protocols/sync";
import * as awarenessProtocol from "y-protocols/awareness";
import { objectRuntime } from "@/server/effect/layers";
import { Habitat } from "@/server/effect/services";
import { spaceRepo } from "@/server/pear/spaceRepo";
import { renderDoc } from "@/lib/render";
import { connectedMembers, docByUri, getDb, upsertDoc } from "@/db";

// The outer wire-protocol byte y-websocket's WebsocketProvider (client)
// wraps every message in — see y-websocket/src/y-websocket.js. This DO
// implements the two message types a client-authoritative-server setup
// actually needs; messageAuth/messageQueryAwareness (2/3) go unhandled,
// matching the reference server's own scope.
const MESSAGE_SYNC = 0;
const MESSAGE_AWARENESS = 1;

const { crdt, markdown } = network.habitat.docs;

// publish writes the doc's state to did's own repo in space: the merged
// Yjs state as a blob in its crdt record and, for the owner's canonical
// copy, the rendered markdown beside it.
const publish = Effect.fn("DocRoom.publish")(function* (
  did: string,
  space: string,
  state: Uint8Array,
  rendered?: { title: string; markdown: string },
) {
  // A room's identity comes from a checked connection or createDoc, so this
  // holds; retrying a doc that isn't one wouldn't help.
  if (!isValidDid(did) || !isSpaceRefString(space)) {
    return yield* Effect.logWarning("malformed doc", { did, space });
  }
  const habitat = yield* Habitat;
  const repo = spaceRepo(habitat, did);
  const at = { space, rkey: "self" };
  const { blob } = yield* habitat.uploadBlob(
    did,
    state,
    "application/octet-stream",
  );
  // The crdt lexicon says its blob is a base64 string, but the record has
  // always carried a blob ref (which the sink reads), so it's written as is.
  yield* repo.putRecord(crdt.$nsid, at, { blob });
  if (rendered) {
    const { title, markdown: content } = rendered;
    yield* repo.put(markdown.main, at, { title, content });
  }
});

export interface DocIdentity {
  spaceUri: string;
  // Optional: a doc shared with this member may not be in this deployment's
  // D1 index, and the member-edit flush writes to the member's own repo and
  // never needs the owner. The owner-republish flush is skipped while this
  // is unknown, mirroring today's `republishCanonical`'s `if (!doc) return;`.
  ownerDid?: string;
}

// This room's storage needs are a single "current state" value plus a small,
// prefix-grouped set of pending-flush entries — the shape Cloudflare's own
// storage-access guidance recommends the key-value API for, over ctx.storage.sql
// (see docs/durable-objects/best-practices/access-durable-objects-storage).
// DocRoom is still a SQLite-backed class (wrangler.jsonc's new_sqlite_classes),
// so this isn't a different storage engine or a smaller size ceiling than SQL
// would have had — ctx.storage.get/put on a SQLite-backed DO reads/writes the
// same per-object database, just without a query builder in front of it.
const DOC_KEY = "doc";
const PENDING_PREFIX = "pending:";

interface StoredDoc {
  spaceUri: string;
  ownerDid?: string;
  state: Uint8Array;
  updatedAt: number;
}

interface PendingFlush {
  kind: "member" | "owner";
  // Whose edit this flush saves: the member whose repo a member flush
  // writes, and the latest editor an owner republish acts for ("" when the
  // edit wasn't a member's).
  memberDid: string;
  firstPushAt: number;
  idleDeadline: number;
}

// The pending-flush key only needs to be unique per (kind, memberDid) — it's
// never parsed back apart, so a DID's own colons in memberDid can't cause
// ambiguity the way splitting the key on ":" would.
function pendingKey(kind: "member" | "owner", memberDid: string): string {
  return `${PENDING_PREFIX}${kind}:${memberDid}`;
}

// syncReplies applies one y-websocket sync message to `doc` and returns every
// message that has to go back, in order.
//
// A client-server sync is only complete when *both* sides have asked the other
// what it is missing. y-protocols spells this out (see y-protocols/sync.js's
// module comment): "When the server receives SyncStep1, it should reply with
// SyncStep2 immediately followed by SyncStep1. The client replies with
// SyncStep2 when it receives SyncStep1." readSyncMessage only ever writes the
// first of those two, so the trailing step 1 has to be appended here.
//
// Without it the handshake is one-way — the client learns everything this room
// has, and the room never learns what the client has that it doesn't — and
// there is no other backfill path. y-websocket's own broadcastMessage writes
// an update to the socket only when one is currently open and keeps no
// outbound queue, so an edit made while the provider is disconnected is
// dropped outright, and on reconnect WebsocketProvider sends only a step 1.
// Every later edit then causally depends on the update the room never got, so
// Yjs parks the whole lot in pendingStructs and the room's document is frozen
// at the last complete update forever — which is what renderDoc goes on
// publishing as the doc's title.
export function syncReplies(
  message: Uint8Array,
  doc: Y.Doc,
  origin: unknown,
): Uint8Array[] {
  const decoder = decoding.createDecoder(message);
  if (decoding.readVarUint(decoder) !== MESSAGE_SYNC) return [];

  const encoder = encoding.createEncoder();
  encoding.writeVarUint(encoder, MESSAGE_SYNC);
  // readSyncMessage does the real work: for a step 1 (the peer's state
  // vector) it writes this doc's matching state back as a step 2; for a step
  // 2/update (an actual edit) it applies it to `doc` directly, firing the
  // "updateV2" listener with `origin` as the transaction origin.
  const type = syncProtocol.readSyncMessage(decoder, encoder, doc, origin);

  const replies: Uint8Array[] = [];
  if (encoding.length(encoder) > 1)
    replies.push(encoding.toUint8Array(encoder));
  if (type === syncProtocol.messageYjsSyncStep1) {
    const ask = encoding.createEncoder();
    encoding.writeVarUint(ask, MESSAGE_SYNC);
    syncProtocol.writeSyncStep1(ask, doc);
    replies.push(encoding.toUint8Array(ask));
  }
  return replies;
}

export class DocRoom extends DurableObject<Env> {
  private ydoc = new Y.Doc();
  // How the room calls pear: outside a request, with its own runtime,
  // acting for the member whose edit it's saving.
  private readonly runtime = objectRuntime(this.env);
  private id: DocIdentity | undefined;
  // Ephemeral (cursor-position-style) presence, not persisted — a
  // hibernation eviction re-running the constructor is expected to reset
  // it, which is fine: presence doesn't need to survive that the way the
  // document content does.
  private awareness = new awarenessProtocol.Awareness(this.ydoc);

  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    ctx.blockConcurrencyWhile(async () => {
      const doc = await ctx.storage.get<StoredDoc>(DOC_KEY);
      if (doc) {
        this.id = { spaceUri: doc.spaceUri, ownerDid: doc.ownerDid };
        Y.applyUpdateV2(this.ydoc, doc.state);
      }
      // Registered only after the load above applies: an "updateV2"
      // listener attached earlier would fire onUpdate for this restore on
      // every cold start/hibernation wake, needlessly re-scheduling a
      // member/owner flush (and its blob upload) for content that
      // hasn't actually changed.
      //
      // Pushed onto `pending` rather than awaited here directly: Yjs's
      // event emitter invokes listeners synchronously and doesn't await
      // them, so a bare `void this.onUpdate(...)` would let onUpdate's I/O
      // keep running after the RPC/webSocketMessage call that triggered
      // the update has already returned — which Workers tears down the
      // I/O context for, surfacing as "Network connection lost" from
      // whatever storage/fetch call was still in flight. Every call site
      // that can trigger a mutation (applyEdit, applyRemote,
      // webSocketMessage's syncProtocol.readSyncMessage) awaits
      // flushPending() immediately after, so this object's own call stack
      // is what actually stays open until the side effects finish.
      this.ydoc.on("updateV2", (update: Uint8Array, origin: unknown) => {
        this.pending.push(this.onUpdate(update, origin));
      });
    });
  }

  private pending: Promise<void>[] = [];

  private async flushPending(): Promise<void> {
    const batch = this.pending;
    this.pending = [];
    await Promise.all(batch);
  }

  async identity(): Promise<DocIdentity> {
    if (!this.id) throw new Error("DocRoom has no identity yet");
    return this.id;
  }

  async snapshot(): Promise<Uint8Array> {
    return Y.encodeStateAsUpdateV2(this.ydoc);
  }

  // applyEdit is the identity-establishing entry point for a member edit
  // applied directly (as opposed to one arriving over an already-open
  // WebSocket, where identity was established at connect time — see
  // fetch()). Kept as its own RPC method rather than folded away: tests
  // exercising the debounced flush/republish behavior use it to simulate
  // an edit without needing a live socket.
  async applyEdit(
    id: DocIdentity,
    memberDid: string,
    update: Uint8Array,
  ): Promise<void> {
    await this.rememberIdentity(id);
    Y.applyUpdateV2(this.ydoc, update, memberDid);
    await this.flushPending();
  }

  // seedIdentity records spaceUri/ownerDid without touching the document.
  // createDoc calls this so the owner-republish alarm knows the owner before
  // the syncer (src/server/sink.ts) would supply it. It is deliberately not an
  // `applyEdit` with an empty update: there is no such thing as a
  // zero-length Yjs update — `Y.applyUpdateV2` throws "Unexpected end of
  // array" on `new Uint8Array(0)` — and even a well-formed empty update
  // (`Y.encodeStateAsUpdateV2(new Y.Doc())`) would schedule a member and an
  // owner flush, publishing an empty blob to two repos for a doc nobody has
  // typed in yet.
  async seedIdentity(id: DocIdentity): Promise<void> {
    await this.rememberIdentity(id);
  }

  // applyRemote merges a synced network.habitat.docs.crdt record's state
  // into the room. The record only carries a blob *reference*, so the sink
  // (src/server/docs/sink.ts) reads the bytes out of the space as the group
  // before calling this — not with the owner's session.
  async applyRemote(id: DocIdentity, update: Uint8Array): Promise<void> {
    await this.rememberIdentity(id);
    const ownerDid = this.id?.ownerDid;
    if (!ownerDid) return;
    // No transaction origin: this update is already the merged/canonical
    // state as its space has it, not a specific member's edit, so onUpdate below
    // must not attribute it to (and re-flush it back into) anyone's repo —
    // only the owner-republish scheduling applies.
    Y.applyUpdateV2(this.ydoc, update);
    await this.flushPending();
  }

  // rememberIdentity records spaceUri/ownerDid the first time any caller
  // supplies them, and never downgrades a known ownerDid back to undefined.
  private async rememberIdentity(id: DocIdentity): Promise<void> {
    const next: DocIdentity = {
      spaceUri: id.spaceUri,
      ownerDid: id.ownerDid ?? this.id?.ownerDid,
    };
    if (
      this.id?.spaceUri === next.spaceUri &&
      this.id?.ownerDid === next.ownerDid
    )
      return;
    this.id = next;
    await this.persist();
  }

  // onUpdate is the single funnel every doc mutation runs through,
  // regardless of source — the ydoc "updateV2" listener registered in the
  // constructor, not a method any caller invokes directly. That's what
  // makes it safe for applyEdit and applyRemote to just call
  // Y.applyUpdateV2 themselves: persistence, live broadcast, and the
  // debounced-flush scheduling all happen exactly once, here, however the
  // update arrived.
  //
  // origin tells us who to attribute the edit to: a WebSocket (a live
  // subscriber's own edit, applied via webSocketMessage's sync-protocol
  // handling below) or a plain memberDid string (applyEdit's direct RPC
  // path) both schedule a member flush; anything else (applyRemote's
  // unset origin, or the constructor's own initial-load apply — though
  // that one never reaches here, see the constructor's comment) does not.
  private async onUpdate(update: Uint8Array, origin: unknown): Promise<void> {
    await this.persist();
    this.broadcast(update, origin instanceof WebSocket ? origin : undefined);
    const memberDid =
      origin instanceof WebSocket
        ? ((origin.deserializeAttachment() as string | null) ?? undefined)
        : typeof origin === "string"
          ? origin
          : undefined;
    if (memberDid) await this.schedule("member", memberDid);
    await this.schedule("owner", memberDid ?? "");
  }

  // fetch handles a WebSocket upgrade for a live subscriber, accepted via
  // the Hibernation API (ctx.acceptWebSocket) rather than plain ws.accept():
  // that's what lets this object be evicted from memory between edits while
  // an editor's tab sits open, instead of being billed Durable Object
  // "duration" continuously for as long as the connection is held — the
  // same wall-clock-not-CPU-time cost that made SapChannel's WebSocket to
  // sap expensive. The
  // Worker route that forwards here (src/routes/ws.$docId.ts) has already
  // done the auth/access check and set these two headers; DocRoom itself
  // has no ACL.
  //
  // Nothing is sent here: y-websocket's WebsocketProvider (the client)
  // always sends sync step 1 as soon as the socket opens, and both halves of
  // this room's answer — its own state, and its own step 1 asking the client
  // for what this room is missing — are written by syncReplies from
  // webSocketMessage below. The reference server (y-websocket-server's
  // setupWSConnection) instead sends its step 1 eagerly here at connect time;
  // replying to the client's step 1 is the same exchange in the order
  // y-protocols/sync.js's module comment actually prescribes, and it still
  // happens on a hibernation wake, where fetch() is not re-run.
  async fetch(request: Request): Promise<Response> {
    if (request.headers.get("Upgrade") !== "websocket") {
      return new Response("expected a websocket upgrade", { status: 426 });
    }
    const docId = request.headers.get("X-Chalk-Doc-Id");
    const memberDid = request.headers.get("X-Chalk-Member-Did");
    if (!docId || !memberDid) {
      return new Response("missing doc/member identity", { status: 400 });
    }
    await this.rememberIdentity({ spaceUri: docId });

    const pair = new WebSocketPair();
    const [client, server] = Object.values(pair);
    this.ctx.acceptWebSocket(server);
    // Persists through hibernation (per the Hibernation API's own
    // serializeAttachment guarantee), so onUpdate can still attribute an
    // edit to the right member's repo after this object has been evicted
    // and woken back up.
    server.serializeAttachment(memberDid);

    return new Response(null, { status: 101, webSocket: client });
  }

  // webSocketMessage is the Hibernation API's per-message handler — see
  // fetch()'s comment on why nothing here keeps the object resident
  // between messages. Every message is y-websocket's own two-level wire
  // format: an outer MESSAGE_SYNC/MESSAGE_AWARENESS byte, then (for sync)
  // y-protocols/sync's own inner step1/step2/update framing.
  // keepStreamOpen keeps the doc's group stream open while editors are
  // connected, so changes made through other clients keep reaching
  // applyRemote: the stream closes itself once nothing has used it for a
  // while (see ../../stream/orgStream.ts). An open y-websocket client renews
  // its awareness state every 15s, so an editor that's merely open counts.
  private streamTouchedAt = 0;
  private keepStreamOpen(): void {
    const now = Date.now();
    if (!this.id || now - this.streamTouchedAt < DocRoom.STREAM_TOUCH_MS) {
      return;
    }
    this.streamTouchedAt = now;
    const org = SpaceRef.parse(this.id.spaceUri).spaceDid;
    const stream = this.env.ORG_STREAM.get(this.env.ORG_STREAM.idFromName(org));
    this.ctx.waitUntil(
      stream.follow(org).then(
        () => {},
        (err: unknown) =>
          console.warn("[docRoom] keeping group stream open failed", err),
      ),
    );
  }
  private static readonly STREAM_TOUCH_MS = 60_000;

  async webSocketMessage(
    ws: WebSocket,
    message: ArrayBuffer | string,
  ): Promise<void> {
    if (typeof message === "string") return; // the protocol is binary-only
    this.keepStreamOpen();
    const decoder = decoding.createDecoder(new Uint8Array(message));
    const messageType = decoding.readVarUint(decoder);
    if (messageType === MESSAGE_SYNC) {
      // syncReplies applies the message and returns both halves of the
      // handshake — this room's state, and its own step 1 asking the client
      // for whatever this room is missing. Its updates are applied
      // synchronously with `ws` as the transaction origin, firing the
      // "updateV2" listener (onUpdate, above); that listener's actual
      // persist/broadcast/schedule work is only awaited below via
      // flushPending(), for the same reason applyEdit/applyRemote do.
      for (const reply of syncReplies(new Uint8Array(message), this.ydoc, ws)) {
        ws.send(reply);
      }
      await this.flushPending();
    } else if (messageType === MESSAGE_AWARENESS) {
      awarenessProtocol.applyAwarenessUpdate(
        this.awareness,
        decoding.readVarUint8Array(decoder),
        ws,
      );
      // Relayed as-is (not re-encoded): the awareness protocol's own
      // update payload is peer-to-peer data this room doesn't otherwise
      // need to inspect, so the already-correctly-framed incoming bytes
      // are exactly what every other subscriber needs to receive too.
      const raw = new Uint8Array(message);
      for (const other of this.ctx.getWebSockets()) {
        if (other === ws) continue;
        try {
          other.send(raw);
        } catch {
          // See broadcast()'s comment: getWebSockets() self-corrects.
        }
      }
    }
  }

  // broadcast reads ctx.getWebSockets() fresh on every call rather than
  // keeping an in-memory subscriber list: a hibernation eviction clears
  // this object's JS heap (including any such list) but not the runtime's
  // own record of which sockets are attached, so getWebSockets() is the
  // only source of truth that survives hibernation. exceptOrigin skips the
  // socket an edit came from — it already has this update applied locally
  // (that's how Yjs's own optimistic local editing works), so echoing it
  // back would just be wasted bandwidth, not incorrect.
  private broadcast(
    update: Uint8Array,
    exceptOrigin: WebSocket | undefined,
  ): void {
    const encoder = encoding.createEncoder();
    encoding.writeVarUint(encoder, MESSAGE_SYNC);
    syncProtocol.writeUpdate(encoder, Y.convertUpdateFormatV2ToV1(update));
    const bytes = encoding.toUint8Array(encoder);
    for (const ws of this.ctx.getWebSockets()) {
      if (ws === exceptOrigin) continue;
      try {
        ws.send(bytes);
      } catch {
        // A send to a socket the runtime hasn't yet reported as closed can
        // still throw; getWebSockets() excludes it on the next call
        // regardless, so there's nothing to clean up here.
      }
    }
  }

  // Policy carried over verbatim from today's DebounceQueue: flush 2s after
  // the last push, but never let more than 10s of edits go unwritten.
  private static readonly IDLE_MS = 2000;
  private static readonly MAX_WAIT_MS = 10000;

  private async schedule(
    kind: "member" | "owner",
    memberDid: string,
  ): Promise<void> {
    // One owner republish covers every editor's changes, so it has one key,
    // and acts for the latest editor.
    const key = pendingKey(kind, kind === "owner" ? "" : memberDid);
    const now = Date.now();
    const existing = await this.ctx.storage.get<PendingFlush>(key);
    await this.ctx.storage.put<PendingFlush>(key, {
      kind,
      memberDid: memberDid || existing?.memberDid || "",
      firstPushAt: existing?.firstPushAt ?? now,
      idleDeadline: now + DocRoom.IDLE_MS,
    });
    await this.rearm();
  }

  // A DO has exactly one alarm, so it is always set to the earliest deadline
  // across every pending entry: min(idleDeadline, firstPushAt + MAX_WAIT_MS).
  private async rearm(): Promise<void> {
    const pending = await this.ctx.storage.list<PendingFlush>({
      prefix: PENDING_PREFIX,
    });
    if (pending.size === 0) return;
    const next = Math.min(
      ...[...pending.values()].map((p) =>
        Math.min(p.idleDeadline, p.firstPushAt + DocRoom.MAX_WAIT_MS),
      ),
    );
    await this.ctx.storage.setAlarm(next);
  }

  async alarm(): Promise<void> {
    const now = Date.now();
    const pending = await this.ctx.storage.list<PendingFlush>({
      prefix: PENDING_PREFIX,
    });
    for (const [key, entry] of pending) {
      const due = Math.min(
        entry.idleDeadline,
        entry.firstPushAt + DocRoom.MAX_WAIT_MS,
      );
      if (due > now) continue;
      // Flush first, delete only once it has actually landed. A throwing
      // flush (pear down, a failed putRecord) makes Cloudflare retry this
      // alarm, and deleting up front would leave that retry with nothing to
      // flush — the edit would never reach the member's repo. Both flushes
      // are safe to repeat: uploadBlob is content-addressed, and pear's
      // PutRecord skips a write that doesn't change the record's CID.
      if (entry.kind === "member") await this.flushMember(entry.memberDid);
      if (entry.kind === "owner") {
        await this.republishCanonical(entry.memberDid);
      }
      // Re-read rather than deleting blind: an edit arriving while the
      // flush above was awaiting the network will have re-scheduled this
      // same key with a later deadline, and that new entry must not be
      // dropped along with the one this iteration just satisfied.
      const current = await this.ctx.storage.get<PendingFlush>(key);
      if (current?.idleDeadline === entry.idleDeadline) {
        await this.ctx.storage.delete(key);
      }
    }
    await this.rearm();
  }

  // flushMember writes the merged state to this member's own repo. It uploads
  // `this.ydoc` — the full merged snapshot, not the queued diffs — because
  // each queued update is an incremental diff, meaningful only relative to the
  // state it was generated against; uploading diffs alone would publish a blob
  // missing everything that predates this batch.
  private async flushMember(memberDid: string): Promise<void> {
    if (!this.id) return;
    await this.runtime.as(memberDid)(
      "DocRoom.flushMember",
      publish(memberDid, this.id.spaceUri, Y.encodeStateAsUpdateV2(this.ydoc)),
    );
  }

  // republishCanonical writes the merged markdown + CRDT snapshot back under
  // the doc owner's own repo. This is itself a network.habitat.docs.crdt
  // write, so it comes back through the syncer looking like a fresh delta.
  // It does not loop: pear's PutRecord skips advancing the record (and the
  // notifyWrite it would cause) when a write does not change the record's
  // CID (see internal/spaces/store.go), so a no-op republish produces no
  // synced change.
  //
  // It acts for editor, the member whose edit it saves: a group's doc is
  // written through the session of the group they approved. With no editor
  // (a remote edit), a group's doc is written acting for a member who
  // connected the group, and a person's doc as that person.
  private async republishCanonical(editor: string): Promise<void> {
    const ownerDid = this.id?.ownerDid;
    if (!this.id || !ownerDid) return;
    const rendered = renderDoc(this.ydoc);
    const [connected] = editor
      ? [editor]
      : await connectedMembers(getDb(this.env), ownerDid);
    await this.runtime.as(connected ?? ownerDid)(
      "DocRoom.republish",
      publish(
        ownerDid,
        this.id.spaceUri,
        Y.encodeStateAsUpdateV2(this.ydoc),
        rendered,
      ),
    );
    const existing = await docByUri(getDb(this.env), this.id.spaceUri);
    await upsertDoc(getDb(this.env), {
      spaceUri: this.id.spaceUri,
      docId: existing?.docId ?? this.id.spaceUri,
      ownerDid,
      title: rendered.title,
    });
  }

  private async persist(): Promise<void> {
    if (!this.id) return;
    await this.ctx.storage.put<StoredDoc>(DOC_KEY, {
      spaceUri: this.id.spaceUri,
      ownerDid: this.id.ownerDid,
      state: Y.encodeStateAsUpdateV2(this.ydoc),
      updatedAt: Date.now(),
    });
  }
}

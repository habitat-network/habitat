/**
 * The app's side of jetstream-spaces (https://github.com/bluesky-social/jetstream-spaces,
 * the compose test bed's `jetstream-spaces`): the control socket that hands it
 * the spaces to follow and fresh read authorization, and its event stream.
 * Just enough of the app WebSocket protocol
 * (external/jetstream-spaces/docs/APP_WEBSOCKET_PROTOCOL.md) for a test: no
 * reconnects, a catalogue that fits one page.
 */
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

/** The secret the daemon reads from --broker-token-file (compose.yaml). */
export const BROKER_TOKEN = readFileSync(
  path.resolve(
    path.dirname(fileURLToPath(import.meta.url)),
    "../../testbed/jetstream-spaces/broker-token",
  ),
  "utf8",
).trim();

/** What getAuthorization answers for a space the app manages. */
export interface Authorization {
  delegationToken: string;
  /** Stable per user consent; the daemon excludes failed ones per attempt. */
  grantId: string;
}

export interface ControlOptions {
  /** host:port of the daemon's private listener. */
  address: string;
  /** Answers getAuthorization for a managed space with a fresh delegation. */
  authorize(space: string): Promise<Authorization>;
}

type Envelope = {
  id: string;
  method?: string;
  params?: Record<string, unknown>;
  result?: Record<string, unknown>;
  error?: string;
};

/**
 * The app control connection (/app). The daemon asks it for the catalogue
 * (listManagedSpaces) and for authorization (getAuthorization); it tells the
 * daemon about new spaces (notifySpaceAvailable).
 */
export class AppControl {
  private readonly spaces = new Set<string>();
  private revision = 0;
  private nextId = 1n;
  private readonly pending = new Map<
    string,
    { resolve(r: Record<string, unknown>): void; reject(e: Error): void }
  >();
  /** Every request the daemon sent, for assertions and failure messages. */
  readonly requests: { method: string; params: unknown; answer: string }[] = [];

  private constructor(
    private readonly ws: WebSocket,
    private readonly opts: ControlOptions,
  ) {
    ws.addEventListener("message", (ev) => void this.onMessage(ev.data));
  }

  static async connect(opts: ControlOptions): Promise<AppControl> {
    // Node's WebSocket (undici) takes handshake headers, which the protocol's
    // bearer secret needs; the DOM typings don't know the option.
    const ws = new WebSocket(`ws://${opts.address}/app`, {
      protocols: ["jetstreamspaces.app.v1"],
      headers: { authorization: `Bearer ${BROKER_TOKEN}` },
    } as unknown as string[]);
    await new Promise<void>((resolve, reject) => {
      ws.addEventListener("open", () => resolve(), { once: true });
      ws.addEventListener(
        "error",
        () => reject(new Error("app control socket failed to open")),
        { once: true },
      );
    });
    if (ws.protocol !== "jetstreamspaces.app.v1")
      throw new Error(`daemon chose subprotocol ${ws.protocol}`);
    return new AppControl(ws, opts);
  }

  /** Adds `space` to the catalogue and hints the daemon to pick it up. */
  async manage(space: string) {
    this.spaces.add(space);
    this.revision++;
    await this.call("notifySpaceAvailable", { space });
  }

  /** Drops `space` from the catalogue; the daemon withdraws it on its next reconcile. */
  withdraw(space: string) {
    this.spaces.delete(space);
    this.revision++;
  }

  close() {
    this.ws.close();
  }

  private call(method: string, params: Record<string, unknown>) {
    const id = String(this.nextId++);
    return new Promise<Record<string, unknown>>((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }

  private async onMessage(data: unknown) {
    const msg = JSON.parse(String(data)) as Envelope;
    if (!msg.method) {
      const call = this.pending.get(msg.id);
      this.pending.delete(msg.id);
      if (msg.error) call?.reject(new Error(msg.error));
      else call?.resolve(msg.result ?? {});
      return;
    }
    let answer: Omit<Envelope, "id">;
    try {
      answer = { result: await this.handle(msg.method, msg.params ?? {}) };
    } catch (err) {
      answer = {
        error: err instanceof ControlError ? err.code : "InternalServerError",
      };
      if (!(err instanceof ControlError))
        console.error("jetstream-spaces %s:", msg.method, err);
    }
    this.requests.push({
      method: msg.method,
      params: msg.params,
      answer: answer.error ?? "ok",
    });
    this.ws.send(JSON.stringify({ id: msg.id, ...answer }));
  }

  private async handle(
    method: string,
    params: Record<string, unknown>,
  ): Promise<Record<string, unknown>> {
    switch (method) {
      case "listManagedSpaces":
        // One page: the cursor is never set.
        if (params.cursor !== undefined)
          throw new ControlError("InvalidRequest");
        return {
          spaces: [...this.spaces].sort(),
          revision: `catalogue-${this.revision}`,
        };
      case "getAuthorization": {
        const space = String(params.space);
        if (!this.spaces.has(space)) throw new ControlError("SpaceNotManaged");
        const { delegationToken, grantId } = await this.opts.authorize(space);
        const excluded = (params.excludeGrantIds as string[] | undefined) ?? [];
        if (excluded.includes(grantId))
          throw new ControlError("NoEligibleGrant");
        return { space, delegationToken, grantId };
      }
      default:
        throw new ControlError("MethodNotFound");
    }
  }
}

class ControlError extends Error {
  constructor(readonly code: string) {
    super(code);
  }
}

/**
 * One event from subscribeEvents, e.g. a
 * network.bsky.jetstream.subscribeEvents#commit: `did` is its author,
 * `space` the space it is in.
 */
export interface SpaceEvent {
  $type?: string;
  did?: string;
  space?: string;
  seq?: number;
  operation?: string;
  collection?: string;
  rkey?: string;
  record?: Record<string, unknown>;
  [key: string]: unknown;
}

/**
 * The daemon's event stream
 * (network.bsky.jetstream.spaces.subscribeEvents), from the start of its
 * archive. Collects every event; `waitFor` waits for one to match.
 */
export class EventStream {
  readonly events: SpaceEvent[] = [];
  private waiters: (() => void)[] = [];

  private constructor(private readonly ws: WebSocket) {
    ws.addEventListener("message", (ev) => {
      this.events.push(decodeFrame(String(ev.data)));
      for (const wake of this.waiters.splice(0)) wake();
    });
  }

  /**
   * Opens the stream from the start of the archive. The daemon refuses
   * subscribers (503) until it has bootstrapped, which needs the app's
   * catalogue: connect AppControl first.
   */
  static async open(
    address: string,
    params: { spaceTypes?: string[] } = {},
    timeoutMs = 30_000,
  ): Promise<EventStream> {
    const query = new URLSearchParams({ cursor: "0" });
    for (const t of params.spaceTypes ?? []) query.append("spaceTypes", t);
    const path = `${address}/xrpc/network.bsky.jetstream.spaces.subscribeEvents?${query}`;
    const deadline = Date.now() + timeoutMs;
    for (;;) {
      // A WebSocket doesn't say why its upgrade failed, so ask over plain
      // HTTP whether the daemon is serving yet.
      const probe = await fetch(`http://${path}`);
      const refusal = await probe.text();
      if (probe.status !== 503) {
        const ws = new WebSocket(`ws://${path}`, ["xrpc.v1.json"]);
        await new Promise<void>((resolve, reject) => {
          ws.addEventListener("open", () => resolve(), { once: true });
          ws.addEventListener(
            "error",
            () => reject(new Error(`event stream failed to open: ${refusal}`)),
            { once: true },
          );
        });
        return new EventStream(ws);
      }
      if (Date.now() > deadline)
        throw new Error(`event stream not ready: ${refusal}`);
      await new Promise((r) => setTimeout(r, 500));
    }
  }

  /** Resolves with the first event (already received or not) that matches. */
  async waitFor(
    match: (e: SpaceEvent) => boolean,
    timeoutMs = 30_000,
  ): Promise<SpaceEvent> {
    const deadline = Date.now() + timeoutMs;
    for (;;) {
      const found = this.events.find(match);
      if (found) return found;
      const left = deadline - Date.now();
      if (left <= 0)
        throw new Error(
          `no matching event in ${timeoutMs}ms; got:\n${this.events
            .map((e) => JSON.stringify(e))
            .join("\n")}`,
        );
      await new Promise<void>((resolve) => {
        const timer = setTimeout(resolve, left);
        this.waiters.push(() => {
          clearTimeout(timer);
          resolve();
        });
      });
    }
  }

  close() {
    this.ws.close();
  }
}

/**
 * An xrpc.v1.json frame: `{"$type":"message","payload":<event>}` for an
 * event; anything else (an error or info frame) is kept whole.
 */
function decodeFrame(text: string): SpaceEvent {
  const frame = JSON.parse(text) as { $type?: string; payload?: SpaceEvent };
  return frame.$type === "message" && frame.payload
    ? frame.payload
    : (frame as SpaceEvent);
}

/** The daemon's source status (getStatus), for failure messages. */
export async function jetstreamSpacesStatus(address: string): Promise<unknown> {
  const res = await fetch(
    `http://${address}/xrpc/network.bsky.jetstream.spaces.getStatus`,
  );
  return res.ok ? res.json() : `${res.status} ${await res.text()}`;
}

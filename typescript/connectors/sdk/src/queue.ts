// The queue consumer: dispatch each message to the connector's handler for
// its lane, ack on success, retry with a delay on failure. Each message is
// handled on its own, so one failure never fails its batch-mates.
// Dead-lettering is the queue's own max_retries + dead_letter_queue.

import { RetryAfter, type Connector, type Envelope, type GroupContext } from "./context.ts";

/** The part of Cloudflare's `Message<T>` the runner uses. */
export interface QueueMessage<T> {
  readonly body: T;
  /** Delivery attempts, starting at 1. */
  readonly attempts: number;
  ack(): void;
  retry(options?: { delaySeconds?: number }): void;
}

/** The part of Cloudflare's `MessageBatch<T>` the runner uses. */
export interface QueueBatch<T> {
  readonly messages: readonly QueueMessage<T>[];
}

/** The most messages Cloudflare Queues' sendBatch takes. */
export const SEND_BATCH = 100;
/** The most bytes it takes: 256 KB, read as the smaller 256,000. */
const SEND_BATCH_BYTES = 256_000;
/** Allowed for each message beside its JSON: Queues counts its metadata too. */
const MESSAGE_OVERHEAD_BYTES = 200;

/** Splits messages, in order, into lists that each fit in one sendBatch. */
export function sendBatches<T>(messages: T[]): T[][] {
  const encoder = new TextEncoder();
  const out: T[][] = [];
  let bytes = 0;
  for (const m of messages) {
    const size = encoder.encode(JSON.stringify(m)).length + MESSAGE_OVERHEAD_BYTES;
    const batch = out.at(-1);
    if (!batch || batch.length === SEND_BATCH || bytes + size > SEND_BATCH_BYTES) {
      out.push([m]);
      bytes = size;
    } else {
      batch.push(m);
      bytes += size;
    }
  }
  return out;
}

/** Backoff for errors other than RetryAfter (RateLimited is one), in seconds. */
export const MAX_BACKOFF_SECONDS = 300;
/** Cloudflare Queues' largest delaySeconds on retry: 24 hours. */
export const MAX_DELAY_SECONDS = 24 * 60 * 60;

/** The retry delay for a message that failed with err on its nth attempt. */
export function retryDelaySeconds(err: unknown, attempts: number): number {
  const seconds =
    err instanceof RetryAfter
      ? err.retryAfterSeconds
      : Math.min(2 ** Math.max(attempts, 0), MAX_BACKOFF_SECONDS);
  // Queues wants a positive integer; round up so the source's delay is met.
  const whole = Number.isFinite(seconds) ? Math.ceil(seconds) : MAX_BACKOFF_SECONDS;
  return Math.min(Math.max(whole, 1), MAX_DELAY_SECONDS);
}

export async function runMessage(
  message: QueueMessage<Envelope>,
  contextFor: (e: Envelope) => GroupContext,
  connector: Connector,
): Promise<void> {
  try {
    const envelope = message.body;
    const ctx = contextFor(envelope);
    switch (envelope.lane) {
      case "access":
        await connector.handleAccess(ctx as GroupContext<"access">, envelope.body);
        break;
      case "content":
        await connector.handleContent(ctx as GroupContext<"content">, envelope.body);
        break;
      default:
        throw new Error(`unknown lane ${String((envelope as { lane?: unknown }).lane)}`);
    }
    message.ack();
  } catch (err) {
    const delaySeconds = retryDelaySeconds(err, message.attempts);
    if (!(err instanceof RetryAfter)) {
      console.error("connector message failed", {
        attempts: message.attempts,
        delaySeconds,
        error: err instanceof Error ? err.message : String(err),
      });
    }
    message.retry({ delaySeconds });
  }
}

/** Handles every message of the batch concurrently; never rejects. */
export async function runBatch(
  batch: QueueBatch<Envelope> | MessageBatch<Envelope>,
  contextFor: (e: Envelope) => GroupContext,
  connector: Connector,
): Promise<void> {
  await Promise.allSettled(
    batch.messages.map((m) => runMessage(m, contextFor, connector)),
  );
}

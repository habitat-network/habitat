// Webhook signatures: HMAC-SHA256 of the raw request body, sent as
// `sha256=<hex>` (GitHub's X-Hub-Signature-256 form; the fake source uses it
// in X-Fake-Signature). Verify over the bytes as received, before parsing.

const PREFIX = "sha256=";
const encoder = new TextEncoder();

type Body = string | ArrayBuffer | Uint8Array;

function bytes(body: Body): Uint8Array<ArrayBuffer> {
  if (typeof body === "string") return encoder.encode(body);
  if (body instanceof Uint8Array) return new Uint8Array(body);
  return new Uint8Array(body);
}

function hmacKey(secret: string, usage: "sign" | "verify"): Promise<CryptoKey> {
  return crypto.subtle.importKey(
    "raw",
    encoder.encode(secret),
    { name: "HMAC", hash: "SHA-256" },
    false,
    [usage],
  );
}

/** Lower-case hex to bytes; undefined if s is not even-length hex. */
function fromHex(s: string): Uint8Array<ArrayBuffer> | undefined {
  if (s.length === 0 || s.length % 2 !== 0 || !/^[0-9a-fA-F]+$/.test(s)) return undefined;
  const out = new Uint8Array(s.length / 2);
  for (let i = 0; i < out.length; i++) out[i] = parseInt(s.slice(2 * i, 2 * i + 2), 16);
  return out;
}

/** The `sha256=<hex>` signature of body under secret. */
export async function signHmacSha256(secret: string, body: Body): Promise<string> {
  const mac = new Uint8Array(
    await crypto.subtle.sign("HMAC", await hmacKey(secret, "sign"), bytes(body)),
  );
  return PREFIX + Array.from(mac, (b) => b.toString(16).padStart(2, "0")).join("");
}

/**
 * Whether header is the `sha256=<hex>` HMAC-SHA256 of rawBody under secret.
 * The comparison is WebCrypto's HMAC verify, which is constant-time; a
 * missing, malformed or wrong-length header is false. An empty secret never
 * verifies, so an unconfigured group accepts nothing.
 */
export async function verifyHmacSha256(
  secret: string,
  rawBody: Body,
  header: string | null | undefined,
): Promise<boolean> {
  if (!secret || !header) return false;
  const value = header.trim();
  if (!value.toLowerCase().startsWith(PREFIX)) return false;
  const signature = fromHex(value.slice(PREFIX.length));
  // SHA-256 MACs are 32 bytes; the length is public, so checking it is safe.
  if (!signature || signature.length !== 32) return false;
  return crypto.subtle.verify("HMAC", await hmacKey(secret, "verify"), signature, bytes(rawBody));
}

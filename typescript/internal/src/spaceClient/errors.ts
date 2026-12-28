import { Predicate, Schema } from "effect";

export class InvalidSpaceRefError extends Schema.TaggedError<InvalidSpaceRefError>()(
  "InvalidSpaceRefError",
  { space: Schema.String },
) {}

export class IdentityError extends Schema.TaggedError<IdentityError>()(
  "IdentityError",
  {
    did: Schema.String,
    message: Schema.String,
  },
) {}

/**
 * Failure to obtain or use a space credential. Only `SpaceDeleted` says anything
 * about the space itself (proposal: "A renewal that fails for any other reason
 * says nothing about the space").
 *
 * `cause` is what the host's `DelegationSource` failed with, when it was the
 * delegation that failed, so a host can recover its own typed error (an
 * expired session, say) from a read that needed one.
 */
export class CredentialError extends Schema.TaggedError<CredentialError>()(
  "CredentialError",
  {
    space: Schema.String,
    reason: Schema.Literals([
      "SpaceDeleted",
      "SpaceNotFound",
      "NotAuthorized",
      "NoDelegation",
      "Transport",
    ]),
    /** The error name the authority refused the credential with, when it answered. */
    error: Schema.optional(Schema.String),
    message: Schema.String,
    cause: Schema.optional(Schema.Defect()),
  },
) {}

/** A non-2xx (or unreadable) XRPC response. `status: 0` means the request never completed. */
export class XrpcError extends Schema.TaggedError<XrpcError>()("XrpcError", {
  method: Schema.String,
  status: Schema.Number,
  error: Schema.optional(Schema.String),
  message: Schema.String,
  /** Worth retrying as-is (network failure, timeout, 5xx, 429, …). */
  transient: Schema.Boolean,
}) {}

export const errorMessage = (error: unknown): string =>
  Predicate.hasProperty(error, "message") && Predicate.isString(error.message)
    ? error.message
    : String(error);

import { Schema } from "effect";
import { HabitatError, messageOf, SessionExpired } from "@/server/xrpc/errors";

// The expected failures of a call to a PDS or the Habitat instance live with
// the XRPC client; they are re-exported so the app has one import for errors.
export { HabitatError, messageOf, SessionExpired };

// The app's expected failures. Every server function runs as an Effect (see
// runEffect in ./run.ts), and these are the errors it can fail with: the
// runner turns each one into the right response (a redirect to /login, or an
// Error whose message the page shows) and logs it at the right level.
// Anything else that goes wrong is a defect: logged in full, and shown to the
// browser only as a generic message.

// NotSignedIn: the request has no session cookie naming a member.
export class NotSignedIn extends Schema.TaggedError<NotSignedIn>()(
  "NotSignedIn",
  {},
) {}

// isRefusal reports whether a call to the Habitat instance failed because
// pear turned the request down (a 4xx: no access, no such space or record,
// a bad request), which a caller may read as "no" or "absent". An expired
// session or pear itself failing is not a refusal.
export function isRefusal(error: unknown): error is HabitatError {
  return (
    error instanceof HabitatError && error.status >= 400 && error.status < 500
  );
}

// NotAMember: the member asked for a group they don't belong to. A group
// they can't see looks the same as one that doesn't exist.
export class NotAMember extends Schema.TaggedError<NotAMember>()("NotAMember", {
  org: Schema.String,
}) {}

// OrgNotConnected: the work needs the group's own OAuth session (creating
// its doc and file spaces, minting delegation tokens), and no admin has
// connected the group to this app yet.
export class OrgNotConnected extends Schema.TaggedError<OrgNotConnected>()(
  "OrgNotConnected",
  { org: Schema.String },
) {}

export class Forbidden extends Schema.TaggedError<Forbidden>()("Forbidden", {
  message: Schema.String,
}) {}

export class NotFound extends Schema.TaggedError<NotFound>()("NotFound", {
  message: Schema.String,
}) {}

export class BadRequest extends Schema.TaggedError<BadRequest>()("BadRequest", {
  message: Schema.String,
}) {}

// Redirect sends the browser somewhere else instead of answering, like
// TanStack Router's redirect() but as a typed failure an Effect can return.
export class Redirect extends Schema.TaggedError<Redirect>()("Redirect", {
  to: Schema.String,
}) {}

export type AppError =
  | NotSignedIn
  | SessionExpired
  | HabitatError
  | NotAMember
  | OrgNotConnected
  | Forbidden
  | NotFound
  | BadRequest
  | Redirect;

// userMessage is what the browser is told about an expected failure.
export function userMessage(error: AppError): string {
  switch (error._tag) {
    case "NotSignedIn":
      return "Sign in to continue";
    case "SessionExpired":
      return "Your session with this group expired. An admin needs to reconnect it.";
    case "HabitatError":
      // A 4xx is pear saying what was wrong with the request; the raw
      // message is for the logs.
      return error.status >= 400 && error.status < 500 && error.detail
        ? error.detail
        : error.message;
    case "NotAMember":
      return "You aren't a member of that group";
    case "OrgNotConnected":
      return "An admin needs to connect this group to the app first";
    case "Forbidden":
    case "NotFound":
    case "BadRequest":
      return error.message;
    case "Redirect":
      return `Redirecting to ${error.to}`;
  }
}

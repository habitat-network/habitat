import { Schema } from "effect";
import {
  HabitatError,
  isRefusal,
  messageOf,
  SessionExpired,
} from "@/server/xrpc/errors";

// The expected failures of a call to a PDS or the Habitat instance live with
// the XRPC client; they are re-exported so the app has one import for errors.
export { HabitatError, isRefusal, messageOf, SessionExpired };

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

// ConnectorsError: a call to the service that runs the group's connectors
// failed, for a reason the caller may tell from others. message is for the page
// (see src/server/connectors.ts).
const ConnectorsFailure = Schema.Literals([
  // It gave no answer, or none that can be used.
  "unreachable",
  // The member's session lacks the permission to call it.
  "signIn",
  "notMember",
  "notAdmin",
  // The connector doesn't run in the group.
  "notSetUp",
  "unknownConnector",
  "unknownOrg",
  "returnTo",
  "invalidSince",
  // It did not accept a request to change something.
  "notAccepted",
]);
export type ConnectorsFailure = typeof ConnectorsFailure.Type;

export class ConnectorsError extends Schema.TaggedError<ConnectorsError>()(
  "ConnectorsError",
  { reason: ConnectorsFailure, message: Schema.String },
) {}

// Redirect sends the browser somewhere else instead of answering, like
// TanStack Router's redirect() but as a typed failure an Effect can return.
export class Redirect extends Schema.TaggedError<Redirect>()("Redirect", {
  to: Schema.String,
}) {}

// DatabaseError: a query of the app's D1 database failed. Nothing the
// member did; they're shown the generic failure.
export class DatabaseError extends Schema.TaggedError<DatabaseError>()(
  "DatabaseError",
  { message: Schema.String, cause: Schema.Defect() },
) {}

export type AppError =
  | NotSignedIn
  | SessionExpired
  | HabitatError
  | NotAMember
  | OrgNotConnected
  | Forbidden
  | NotFound
  | BadRequest
  | ConnectorsError
  | DatabaseError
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
    case "ConnectorsError":
      return error.message;
    case "DatabaseError":
      return "Something went wrong on our side. Try again.";
    case "Redirect":
      return `Redirecting to ${error.to}`;
  }
}

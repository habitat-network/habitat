// The hosts that mean an app on the person's own computer, as pear allows for
// an http redirect.
const loopback = ["127.0.0.1", "localhost", "::1"];

// RedirectNote says where the answer to a sign-in goes. An app chooses its own
// name, so this is what a person can check. target is empty for an app that the
// consent page names by the host of its metadata document instead.
export function RedirectNote({ target }: { target?: string }) {
  if (!target) return null;
  return (
    <p className="text-sm wrap-anywhere text-muted-foreground">
      You'll be sent to{" "}
      {loopback.includes(target) ? "an app on this computer" : target} when you
      finish.
    </p>
  );
}

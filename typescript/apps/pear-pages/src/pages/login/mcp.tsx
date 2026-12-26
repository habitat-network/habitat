import { Head } from "@inertiajs/react";
import { HandleForm } from "@/components/HandleForm";
import { RedirectNote } from "@/components/RedirectNote";

// MCP OAuth handle prompt. pear's MCP authorization endpoint
// (internal/oauthserver, OAuthServer.mcpAuthorize) redirects here once it
// has validated the client's request, which the page names in its request
// prop. Submitting posts the handle back to /mcp/oauth/authorize/submit,
// which signs the user in the same way the regular Habitat login flow does
// and sends the browser on to sign in, or back here with the handle's error.
type Props = {
  request: string;
  clientName: string;
  // Who to prefill: the request's login_hint. Empty for no one.
  loginHint: string;
  // Where the answer goes; see RedirectNote.
  redirectTarget?: string;
};

export default function McpLoginPage({
  request,
  clientName,
  loginHint,
  redirectTarget,
}: Props) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Sign in" />
      <h1 className="text-2xl font-semibold">Sign in to Habitat</h1>
      <p className="text-sm text-muted-foreground">
        {clientName ? (
          <>
            <span className="font-medium text-foreground">{clientName}</span>{" "}
            wants to connect to your Habitat data.
          </>
        ) : (
          "An application wants to connect to your Habitat data."
        )}{" "}
        Enter your handle to sign in.
      </p>
      <HandleForm
        action="/mcp/oauth/authorize/submit"
        fields={{ request }}
        defaultHandle={loginHint}
      >
        <RedirectNote target={redirectTarget} />
      </HandleForm>
    </div>
  );
}

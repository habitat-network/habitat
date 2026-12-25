import { Head, useForm } from "@inertiajs/react";
import {
  Button,
  Field,
  FieldError,
  FieldLabel,
  Input,
} from "internal/components/ui";
import type { FormEvent } from "react";
import { fieldError, useFieldErrors } from "@/components/errors";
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
  // Who to prefill: the request's login_hint, else whoever last signed in
  // through pear. Empty for no one.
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
  const form = useForm({ request, handle: loginHint });
  const errors = useFieldErrors(form);

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post("/mcp/oauth/authorize/submit");
  };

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
      <form onSubmit={onSubmit}>
        <fieldset disabled={form.processing} className="flex flex-col gap-4">
          <Field data-invalid={!!errors.handle}>
            <FieldLabel htmlFor="handle">Handle</FieldLabel>
            <Input
              id="handle"
              name="handle"
              placeholder="alice.example.com"
              autoFocus
              autoCapitalize="none"
              value={form.data.handle}
              onChange={(e) => form.setData("handle", e.target.value)}
              aria-invalid={!!errors.handle}
            />
            <FieldError errors={fieldError(errors.handle)} />
          </Field>
          <RedirectNote target={redirectTarget} />
          <Button type="submit">
            {form.processing ? "Signing in..." : "Continue"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}

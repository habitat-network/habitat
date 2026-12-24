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

// Standalone sign-in to pear's own session (internal/oauthserver,
// sessionSignInPage), outside any app's authorization request. Pages such as
// the connection page send a person here, then get them back at return.
type Props = {
  // The path on pear to go back to once signed in.
  return: string;
  // Who to prefill: the link's login_hint, else whoever last signed in.
  loginHint: string;
  // Who the session belongs to now, "" for no one.
  signedInAs: string;
};

export default function SessionSignInPage({
  return: returnTo,
  loginHint,
  signedInAs,
}: Props) {
  const form = useForm({ return: returnTo, handle: loginHint });
  const errors = useFieldErrors(form);
  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post("/ui/session/sign-in");
  };
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Sign in" />
      <h1 className="text-2xl font-semibold">Sign in to Habitat</h1>
      {signedInAs && (
        <p className="text-sm text-muted-foreground">
          You're signed in as{" "}
          <span className="font-medium text-foreground">{signedInAs}</span>.
          Sign in again to continue as someone else.
        </p>
      )}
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
          <Button type="submit">
            {form.processing ? "Signing in..." : "Continue"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}

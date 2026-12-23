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

// Sign-in outside an app's authorization request. pear
// (internal/oauthserver, OAuthServer.sessionSignInPage) sends a person here
// when a page needs someone who isn't signed in to this browser. Submitting
// sends them to sign in with their login provider, then back to the path in
// the return prop.
type Props = {
  return: string;
  // Who to prefill: the page's login_hint, else whoever last signed in
  // through pear. Empty for no one.
  loginHint: string;
};

export default function SignInPage({ return: returnPath, loginHint }: Props) {
  const form = useForm({ return: returnPath, handle: loginHint });
  const errors = useFieldErrors(form);

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post("/ui/session/sign-in");
  };

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Sign in" />
      <h1 className="text-2xl font-semibold">Sign in to Habitat</h1>
      <p className="text-sm text-muted-foreground">
        Enter your handle to continue.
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
          <Button type="submit">
            {form.processing ? "Signing in..." : "Continue"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}

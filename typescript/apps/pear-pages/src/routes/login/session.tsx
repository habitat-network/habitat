import { useEffect } from "react";
import {
  Button,
  Field,
  FieldError,
  FieldLabel,
  Input,
} from "internal/components/ui";
import { readRememberedLogin } from "internal";
import { pageTitle } from "@/components/Brand";
import { fetchSession, isSafeReturnTo } from "@/lib/session";
import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { useForm } from "react-hook-form";

// First-party sign-in. Pages that need a signed-in user send the browser here
// (see requireSession in @/lib/session) with the path to come back to. pear's
// POST /ui-api/sign-in validates return_to, starts the provider login, and
// after it completes sets the session cookie and redirects to return_to.
export const Route = createFileRoute("/login/session")({
  head: () => pageTitle("Sign in"),
  validateSearch: z.object({
    return_to: z.string().default("/ui/"),
  }),
  component: SessionLoginPage,
});

type FormValues = { handle: string };

function SessionLoginPage() {
  const { return_to: returnTo } = Route.useSearch();

  const {
    register,
    handleSubmit,
    setError,
    formState: { isSubmitting, errors },
  } = useForm<FormValues>({
    defaultValues: { handle: readRememberedLogin()?.handle ?? "" },
  });

  const safe = isSafeReturnTo(returnTo);

  // Already signed in: skip the form. Only follow paths the server would
  // accept as return_to.
  useEffect(() => {
    if (!safe) {
      return;
    }
    fetchSession()
      .then((session) => {
        if (session) {
          window.location.href = returnTo;
        }
      })
      .catch(() => {
        // Fall through to the form.
      });
  }, [returnTo, safe]);

  const onSubmit = async ({ handle }: FormValues) => {
    try {
      const res = await fetch("/ui-api/sign-in", {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ handle, return_to: returnTo }),
      });
      const body = (await res.json().catch(() => ({}))) as {
        redirect?: string;
        message?: string;
      };
      if (!res.ok) {
        throw new Error(body.message || "Sign in failed. Try again.");
      }
      if (!body.redirect) {
        throw new Error("Sign in failed. Try again.");
      }
      window.location.href = body.redirect;
    } catch (err) {
      setError("root", {
        message: err instanceof Error ? err.message : "Unknown error",
      });
    }
  };

  if (!safe) {
    return (
      <div className="flex w-full max-w-md flex-col gap-4">
        <h1 className="text-2xl font-semibold">Can't sign in</h1>
        <p className="text-sm text-muted-foreground">
          This sign-in link is not valid. Go back and try again.
        </p>
      </div>
    );
  }

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <h1 className="text-2xl font-semibold">Sign in to Habitat</h1>
      <p className="text-sm text-muted-foreground">
        Enter your handle to sign in.
      </p>
      <form onSubmit={handleSubmit(onSubmit)}>
        <fieldset disabled={isSubmitting} className="flex flex-col gap-4">
          <Field>
            <FieldLabel>Handle</FieldLabel>
            <Input
              placeholder="alice.example.com"
              autoFocus
              autoCapitalize="none"
              {...register("handle", { required: true })}
            />
            <FieldError errors={[errors.handle]} />
          </Field>
          <FieldError errors={[errors.root]} />
          <Button type="submit">
            {isSubmitting ? "Signing in..." : "Continue"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}

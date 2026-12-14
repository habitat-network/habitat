import {
  Button,
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
  Input,
  Textarea,
} from "internal/components/ui";
import { pageTitle } from "@/components/Brand";
import { createFileRoute } from "@tanstack/react-router";
import { useState } from "react";

// FormError is why pear sent the form back instead of on to sign in: a
// problem with one field, or with the form as a whole when field is empty.
type FormError = { field?: string; message: string };

type CreateGroupInfo = {
  clientName: string;
  clientUri: string;
  logoUri: string;
  // Who to prefill as the creator: the account the app said is signed in,
  // or whoever last signed in through pear. Empty when pear knows no one.
  creator?: string;
  // Set when the app named the creator: they can't change it, and pear
  // signs in that account.
  creatorFixed?: boolean;
  // What was submitted last, when pear sent the form back (or the creator
  // came back to it from signing in).
  form?: {
    displayName: string;
    handle: string;
    description: string;
    creator: string;
  };
  error?: FormError;
};

// Create-group page. pear's authorization endpoint redirects here when an
// app asks to create a group (prompt=create). The person names the group
// and gives their own handle (prefilled when the app or pear knows it). The
// same endpoint checks the handle is free and sends them to sign in; only
// once they have does it create the group with them as its admin and hand
// the app a session for it. A taken or invalid handle, before or after
// signing in, brings them back here with the form as they left it and the
// problem shown on its field.
export const Route = createFileRoute("/login/create-group")({
  head: () => pageTitle("Create a group"),
  loader: async (): Promise<CreateGroupInfo> => {
    const res = await fetch("/oauth/create-group");
    if (!res.ok) throw new Error("This sign-in request has expired");
    return (await res.json()) as CreateGroupInfo;
  },
  component: CreateGroupPage,
});

function CreateGroupPage() {
  const { clientName, clientUri, logoUri, creator, creatorFixed, form, error } =
    Route.useLoaderData();
  const [submitting, setSubmitting] = useState(false);
  const [handle] = useState("");
  const client = clientName || clientUri;
  const errorFor = (field: string) =>
    error && error.field === field ? [error] : undefined;

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <div className="flex items-center gap-2">
        {logoUri && <img src={logoUri} alt="" className="h-8 w-8 rounded" />}
        <p className="font-medium">
          {client} wants to create an Atmosphere Group
        </p>
      </div>
      <p className="text-sm text-muted-foreground">
        Habitat uses the{" "}
        <a
          href="https://www.atmospheregroups.org/"
          className="underline underline-offset-2 hover:text-foreground"
        >
          Atmosphere Groups standard
        </a>{" "}
        to host your group and manages members and access. You can move to
        another provider at any time.
      </p>
      <form
        method="POST"
        action="/oauth/create-group"
        onSubmit={() => setSubmitting(true)}
      >
        {/* Not disabled while submitting: a disabled fieldset's fields
            are left out of the form data the browser sends. */}
        <fieldset className="flex flex-col gap-4">
          <Field data-invalid={!!errorFor("displayName")}>
            <FieldLabel htmlFor="displayName">Group name</FieldLabel>
            <Input
              id="displayName"
              name="displayName"
              required
              autoFocus={!error}
              defaultValue={form?.displayName ?? ""}
              aria-invalid={!!errorFor("displayName")}
            />
            <FieldError errors={errorFor("displayName")} />
          </Field>
          <Field data-invalid={!!errorFor("handle")}>
            <FieldLabel htmlFor="handle">Group handle</FieldLabel>
            <Input
              id="handle"
              name="handle"
              required
              pattern="[a-zA-Z0-9]+"
              maxLength={32}
              autoFocus={error?.field === "handle"}
              defaultValue={form?.handle ?? ""}
              aria-invalid={!!errorFor("handle")}
            />
            {errorFor("handle") ? (
              <FieldError errors={errorFor("handle")} />
            ) : (
              <FieldDescription>
                Letters and digits. This shows up as{" "}
                <span className="whitespace-nowrap">
                  {handle.trim() || "mygroup"}.id.habitat.network
                </span>
              </FieldDescription>
            )}
          </Field>
          <Field>
            <FieldLabel htmlFor="description">Description</FieldLabel>
            <Textarea
              id="description"
              name="description"
              defaultValue={form?.description ?? ""}
            />
          </Field>
          <Field data-invalid={!!errorFor("creator")}>
            <FieldLabel htmlFor="creator">Your handle</FieldLabel>
            <p className="text-sm text-muted-foreground">
              You'll be the group's admin. Sign in with your AT Protocol handle.
            </p>
            <Input
              id="creator"
              name="creator"
              placeholder="alice.example.com"
              defaultValue={
                creatorFixed ? creator : (form?.creator ?? creator ?? "")
              }
              readOnly={creatorFixed}
              className={creatorFixed ? "text-muted-foreground" : undefined}
              autoFocus={error?.field === "creator"}
              aria-invalid={!!errorFor("creator")}
              required
            />
            {creatorFixed && (
              <FieldDescription>
                The account you're signed in to {client} with.
              </FieldDescription>
            )}
            <FieldError errors={errorFor("creator")} />
          </Field>
          {error && !error.field && <FieldError errors={[error]} />}
          <Button type="submit" disabled={submitting}>
            {submitting ? "Continuing..." : "Create group"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}
